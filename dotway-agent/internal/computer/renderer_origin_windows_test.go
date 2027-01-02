package computer

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Native fixture for renderer origin. It rebuilds the EgoLite and Zalo window
// structure from this test executable: one process owns a top-level window and
// another draws its whole client area. Every window is synthetic, small and
// never activated, so it can run while someone uses the PC. Only the fixture's
// own application scope is granted; nothing else can be rendered.
const (
	originQA     = "DOTWAY_NATIVE_RENDERER_ORIGIN_QA"
	originSpec   = "DOTWAY_QA_RENDERER_SPEC"
	originImages = "DOTWAY_QA_RENDERER_IMAGES"
	originHelper = "-test.run=^TestRendererFixtureProcess$"
	originLife   = 45 * time.Second
)

var (
	getClientRect  = user32.NewProc("GetClientRect")
	clientToScreen = user32.NewProc("ClientToScreen")
)

func windowsClientBounds(hwnd uintptr) image.Rectangle {
	var client winRect
	var origin struct{ X, Y int32 }
	if ok, _, _ := getClientRect.Call(hwnd, uintptr(unsafe.Pointer(&client))); ok == 0 {
		return image.Rectangle{}
	}
	if ok, _, _ := clientToScreen.Call(hwnd, uintptr(unsafe.Pointer(&origin))); ok == 0 {
		return image.Rectangle{}
	}
	return client.image().Add(image.Pt(int(origin.X), int(origin.Y)))
}

type originFixtureSpec struct {
	Role      string // owner, renderer or decoy
	Bounds    Bounds
	Parent    uintptr
	Class     string
	Spawn     string // executable that the owner starts as its renderer
	Surface   string // window class of that renderer
	Child     Bounds
	Sandbox   bool // the renderer runs with the rights of a browser's GPU process
	Protected bool
	Stdin     bool // stop when the test closes the pipe
}

type originFixtureEvent struct {
	Role string
	HWND uintptr
	PID  int
	Err  string `json:",omitempty"`
}

var (
	originOwnerColor = color.RGBA{96, 96, 96, 255}
	originDecoyColor = color.RGBA{200, 0, 200, 255}
	originQuadrants  = [4]color.RGBA{{220, 40, 40, 255}, {40, 200, 60, 255}, {50, 80, 230, 255}, {240, 200, 40, 255}}
)

func originQuadrant(size, p image.Point) color.RGBA {
	i := 0
	if p.X >= size.X/2 {
		i++
	}
	if p.Y >= size.Y/2 {
		i += 2
	}
	return originQuadrants[i]
}

var originRole string

var originFixtureProc = windows.NewCallback(func(hwnd uintptr, msg uint32, wparam, lparam uintptr) uintptr {
	switch msg {
	case goldenWM_ERASEBKGND:
		return 1
	case goldenWM_MOUSEACTIVATE:
		return goldenMA_NOACTIVATE
	case goldenWM_PAINT:
		var paint goldenPaintStruct
		hdc, _, _ := goldenBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&paint)))
		var client winRect
		getClientRect.Call(hwnd, uintptr(unsafe.Pointer(&client)))
		size := client.image().Size()
		fill := func(r image.Rectangle, c color.RGBA) {
			goldenFill(hdc, goldenRect{int32(r.Min.X), int32(r.Min.Y), int32(r.Max.X), int32(r.Max.Y)}, c.R, c.G, c.B)
		}
		switch originRole {
		case "renderer":
			half := size.Div(2)
			for _, r := range []image.Rectangle{
				image.Rect(0, 0, half.X, half.Y), image.Rect(half.X, 0, size.X, half.Y),
				image.Rect(0, half.Y, half.X, size.Y), image.Rect(half.X, half.Y, size.X, size.Y),
			} {
				fill(r, originQuadrant(size, r.Min))
			}
		case "decoy":
			fill(image.Rectangle{Max: size}, originDecoyColor)
		default:
			fill(image.Rectangle{Max: size}, originOwnerColor)
		}
		goldenEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&paint)))
		return 0
	}
	result, _, _ := goldenDefWindowProc.Call(hwnd, uintptr(msg), wparam, lparam)
	return result
})

// TestRendererFixtureProcess is the body of one helper process.
func TestRendererFixtureProcess(t *testing.T) {
	raw := os.Getenv(originSpec)
	if raw == "" {
		t.Skip("helper process only")
	}
	var spec originFixtureSpec
	err := json.Unmarshal([]byte(raw), &spec)
	if err == nil {
		err = runOriginFixture(spec)
	}
	if err != nil {
		_ = json.NewEncoder(os.Stdout).Encode(originFixtureEvent{Role: spec.Role, PID: os.Getpid(), Err: err.Error()})
	}
}

func runOriginFixture(spec originFixtureSpec) error {
	end, err := beginWindows(context.Background())
	if err != nil {
		return err
	}
	defer end()
	originRole = spec.Role
	class, err := windows.UTF16PtrFromString(spec.Class)
	if err != nil {
		return err
	}
	title, _ := windows.UTF16PtrFromString("Dotway QA - synthetic " + spec.Role)
	instance, _, _ := goldenGetModuleHandle.Call(0)
	reg := fixtureWinClass{proc: originFixtureProc, instance: instance, name: class}
	reg.size = uint32(unsafe.Sizeof(reg))
	if id, _, err := goldenRegisterClassEx.Call(uintptr(unsafe.Pointer(&reg))); id == 0 {
		return winError("RegisterClassExW", err)
	}
	ex, style := uintptr(goldenWS_EX_TOPMOST|goldenWS_EX_TOOLWINDOW|goldenWS_EX_NOACTIVATE), uintptr(0x02CC0000) // caption, resize border, clip children
	switch spec.Role {
	case "renderer":
		ex, style = 4, 0x50000000 // WS_EX_NOPARENTNOTIFY; WS_CHILD | WS_VISIBLE
	case "decoy":
		style = goldenWS_POPUP
	}
	if spec.Role == "renderer" && spec.Sandbox {
		// Windows refuses a parent of higher integrity here. As in Chromium,
		// the surface starts under a hidden window of its own process and the
		// side with more rights moves it into the browser window.
		static, _ := windows.UTF16PtrFromString("Static")
		hidden, _, err := createWindowW.Call(goldenWS_EX_TOOLWINDOW|goldenWS_EX_NOACTIVATE, uintptr(unsafe.Pointer(static)), 0, goldenWS_POPUP, 0, 0, 1, 1, 0, 0, instance, 0)
		if hidden == 0 {
			return winError("CreateWindowExW", err)
		}
		defer destroyWindow.Call(hidden)
		spec.Parent = hidden
	}
	b := spec.Bounds
	hwnd, _, err := createWindowW.Call(ex, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(title)), style,
		uintptr(int64(b.X)), uintptr(int64(b.Y)), uintptr(b.Width), uintptr(b.Height), spec.Parent, 0, instance, 0)
	if hwnd == 0 {
		return winError("CreateWindowExW", err)
	}
	defer destroyWindow.Call(hwnd)
	if spec.Protected {
		if ok, _, err := goldenSetDisplayAffinity.Call(hwnd, 1); ok == 0 { // WDA_MONITOR
			return winError("SetWindowDisplayAffinity", err)
		}
	}
	if spec.Role != "renderer" {
		goldenSetWindowPos.Call(hwnd, goldenHWND_TOPMOST, 0, 0, 0, 0, goldenSWP_NOACTIVATE|goldenSWP_SHOWWINDOW|3) // NOSIZE | NOMOVE
	}
	goldenUpdate.Call(hwnd)
	if err := json.NewEncoder(os.Stdout).Encode(originFixtureEvent{Role: spec.Role, HWND: hwnd, PID: os.Getpid()}); err != nil {
		return err
	}
	if spec.Spawn != "" {
		child := originCommand(spec.Spawn, originFixtureSpec{Role: "renderer", Class: spec.Surface, Parent: hwnd, Bounds: spec.Child, Sandbox: spec.Sandbox})
		child.Stdout = os.Stdout
		if spec.Sandbox {
			token, err := restrictedToken()
			if err != nil {
				return err
			}
			defer token.Close()
			child.SysProcAttr.Token = syscall.Token(token)
		}
		if err := child.Start(); err != nil {
			return err
		}
		defer func() { _ = child.Wait() }()
		defer destroyWindow.Call(hwnd) // ends the renderer before Wait
	}
	stop := make(chan struct{})
	if spec.Stdin {
		go func() { _, _ = io.Copy(io.Discard, os.Stdin); close(stop) }()
	}
	isWindow := user32.NewProc("IsWindow")
	wait, peek := user32.NewProc("MsgWaitForMultipleObjectsEx"), user32.NewProc("PeekMessageW")
	for deadline := time.Now().Add(originLife); time.Now().Before(deadline); {
		select {
		case <-stop:
			return nil
		default:
		}
		if alive, _, _ := isWindow.Call(hwnd); alive == 0 {
			return nil // the owner closed its window
		}
		wait.Call(0, 0, 20, 0x04FF, 4)
		var message goldenMessage
		for {
			if ok, _, _ := peek.Call(uintptr(unsafe.Pointer(&message)), 0, 0, 0, 1); ok == 0 {
				break
			}
			goldenTranslateMessage.Call(uintptr(unsafe.Pointer(&message)))
			goldenDispatchMessage.Call(uintptr(unsafe.Pointer(&message)))
		}
	}
	return nil
}

func originCommand(exe string, spec originFixtureSpec) *exec.Cmd {
	raw, _ := json.Marshal(spec)
	cmd := exec.Command(exe, originHelper, "-test.timeout=90s")
	cmd.Env = append(os.Environ(), originSpec+"="+string(raw))
	cmd.SysProcAttr = &windows.SysProcAttr{HideWindow: true}
	return cmd
}

// restrictedToken is this process's token as Chromium gives it to its GPU
// process: no rights of an administrator and low integrity.
func restrictedToken() (windows.Token, error) {
	var own, restricted windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ALL_ACCESS, &own); err != nil {
		return 0, err
	}
	defer own.Close()
	// Windows calls a token elevated as long as one of these groups counts:
	// Administrators, and local accounts that belong to it.
	var deny [2]windows.SIDAndAttributes
	for i, group := range []string{"S-1-5-32-544", "S-1-5-114"} {
		sid, err := windows.StringToSid(group)
		if err != nil {
			return 0, err
		}
		deny[i].Sid = sid
	}
	create := windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateRestrictedToken")
	const disableMaxPrivilege = 1
	if ok, _, err := create.Call(uintptr(own), disableMaxPrivilege, uintptr(len(deny)), uintptr(unsafe.Pointer(&deny[0])), 0, 0, 0, 0, uintptr(unsafe.Pointer(&restricted))); ok == 0 {
		return 0, winError("CreateRestrictedToken", err)
	}
	low, err := windows.CreateWellKnownSid(windows.WinLowLabelSid)
	if err != nil {
		restricted.Close()
		return 0, err
	}
	label := windows.Tokenmandatorylabel{Label: windows.SIDAndAttributes{Sid: low, Attributes: windows.SE_GROUP_INTEGRITY}}
	if err := windows.SetTokenInformation(restricted, windows.TokenIntegrityLevel, (*byte)(unsafe.Pointer(&label)), label.Size()); err != nil {
		restricted.Close()
		return 0, err
	}
	return restricted, nil
}

type originFixture struct {
	t      *testing.T
	events chan originFixtureEvent
	pids   map[int]bool
}

func (f *originFixture) start(exe string, spec originFixtureSpec) (stop func()) {
	f.t.Helper()
	spec.Stdin = true
	cmd := originCommand(exe, spec)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		f.t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		f.t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		f.t.Fatal(err)
	}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			var event originFixtureEvent
			if json.Unmarshal(scanner.Bytes(), &event) == nil && event.Role != "" {
				f.events <- event
			}
		}
	}()
	stopped := false
	stop = func() {
		if stopped {
			return
		}
		stopped = true
		_ = stdin.Close()
		select {
		case <-drained:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill() // only the helper started above
		}
		_ = cmd.Wait()
	}
	f.t.Cleanup(stop)
	return stop
}

func (f *originFixture) wait(role string) originFixtureEvent {
	f.t.Helper()
	select {
	case event := <-f.events:
		if event.Err != "" || event.Role != role {
			f.t.Fatalf("waiting for %s: %+v", role, event)
		}
		f.pids[event.PID] = true
		return event
	case <-time.After(10 * time.Second):
		f.t.Fatalf("%s did not start", role)
		return originFixtureEvent{}
	}
}

func (f *originFixture) checkForeground() {
	f.t.Helper()
	hwnd, _, _ := foregroundWindow.Call()
	var pid uint32
	windowThreadProcess.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if f.pids[int(pid)] {
		f.t.Fatal("a fixture window took the foreground")
	}
}

type originShot struct {
	img    *image.RGBA
	report CaptureReport
}

// capture uses the product entry point. The PC is in use, so an unrelated
// window may change the stack; that is a clean refusal and is observed again.
func (f *originFixture) capture(region image.Rectangle, allow func(Window) bool) (originShot, error) {
	var err error
	for range 40 {
		var shot originShot
		var img image.Image
		img, err = winDesktop{}.CaptureScoped(WithCaptureReport(f.t.Context(), &shot.report), region, allow)
		if err == nil {
			shot.img = img.(*image.RGBA)
			return shot, nil
		}
		if img != nil {
			f.t.Fatalf("pixels returned together with %v", err)
		}
		if !errors.Is(err, ErrWindowChanging) {
			return originShot{}, err
		}
		time.Sleep(50 * time.Millisecond)
	}
	return originShot{}, err
}

type originWindow struct {
	rect, client image.Rectangle
	child        image.Rectangle
	scope        string
}

func (f *originFixture) describe(owner, renderer uintptr) originWindow {
	f.t.Helper()
	end, err := beginWindows(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	defer end()
	w, err := describeWindowsWindow(owner, false)
	if err != nil || !w.Controllable || w.ScopeID == "" {
		f.t.Fatalf("fixture owner is not an ordinary application window: %+v %v", w, err)
	}
	var child winRect
	windowRect.Call(renderer, uintptr(unsafe.Pointer(&child)))
	return originWindow{rect: w.Bounds.rectangle(), client: windowsClientBounds(owner), child: child.image(), scope: w.ScopeID}
}

// checkSandboxed proves that the fixture has the tokens of a real browser. An
// ordinary user has no elevated owner to test, so there both sides are equal.
func (f *originFixture) checkSandboxed(owner, renderer uintptr) {
	f.t.Helper()
	o, err := describeWindowsWindow(owner, false)
	r, rerr := describeWindowsWindow(renderer, false)
	if err != nil || rerr != nil {
		f.t.Fatal(err, rerr)
	}
	f.t.Logf("owner elevated=%v, renderer elevated=%v controllable=%v", o.Elevated, r.Elevated, r.Controllable)
	if r.Elevated || o.Elevated != windows.GetCurrentProcessToken().IsElevated() {
		f.t.Fatal("the fixture does not reproduce the sandbox of a browser")
	}
}

// compare counts renderer pixels that are exact, opaque black or anything
// else, skipping covered areas and the quadrant seams.
func (f *originFixture) compare(shot originShot, region image.Rectangle, w originWindow, skip image.Rectangle) (exact, black, other int) {
	content := w.client.Intersect(w.child).Inset(3)
	others := map[color.RGBA]int{}
	defer func() {
		if other > 0 {
			f.t.Logf("unexpected colors: %v", others)
		}
	}()
	size := w.child.Size()
	for y := content.Min.Y; y < content.Max.Y; y += 3 {
		for x := content.Min.X; x < content.Max.X; x += 3 {
			p := image.Pt(x, y)
			q := p.Sub(w.child.Min)
			if p.In(skip) || max(q.X-size.X/2, size.X/2-q.X) < 3 || max(q.Y-size.Y/2, size.Y/2-q.Y) < 3 {
				continue
			}
			got := shot.img.RGBAAt(x-region.Min.X, y-region.Min.Y)
			switch got {
			case originQuadrant(size, q):
				exact++
			case color.RGBA{0, 0, 0, 255}:
				black++
			default:
				other++
				others[got]++
			}
		}
	}
	return exact, black, other
}

func (f *originFixture) save(name string, shot originShot) {
	dir := os.Getenv(originImages)
	if dir == "" {
		return
	}
	file, err := os.Create(filepath.Join(dir, name+".png"))
	if err != nil {
		f.t.Fatal(err)
	}
	defer file.Close()
	if err := png.Encode(file, shot.img); err != nil {
		f.t.Fatal(err)
	}
}

// The fixture goes to a display that does not show the foreground window.
func originPlace(t *testing.T) image.Point {
	displays, err := winDesktop{}.Displays(t.Context())
	if err != nil || len(displays) == 0 {
		t.Fatal("no display")
	}
	foreground, _ := goldenForeground(t.Context())
	chosen := displays[0].Bounds.rectangle()
	best := -1
	for _, d := range displays {
		r := d.Bounds.rectangle()
		seen := r.Intersect(foreground.Bounds.rectangle())
		if free := r.Dx()*r.Dy() - seen.Dx()*seen.Dy(); free > best {
			best, chosen = free, r
		}
	}
	return image.Pt(chosen.Max.X-460, chosen.Max.Y-420)
}

func TestNativeRendererOriginFixture(t *testing.T) {
	if os.Getenv(originQA) != "1" {
		t.Skip("set " + originQA + "=1 to show small synthetic windows without activating them")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(t.TempDir(), "dotway-qa-other-app.exe")
	if err := os.WriteFile(foreign, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	at := originPlace(t)
	place := BoundsOf(image.Rectangle{Min: at, Max: at.Add(image.Pt(380, 260))})
	fits, oversized := Bounds{Width: 900, Height: 900}, Bounds{Width: 2560, Height: 1554}
	for _, tc := range []struct {
		name      string
		surface   string // Chromium's when empty
		spawn     string // started by the window's own process
		outside   bool   // same executable, started by this test instead
		class     string
		child     Bounds
		protected bool
		sandbox   bool
		visible   bool
	}{
		{name: "window-own-renderer", spawn: self, child: Bounds{Width: 362, Height: 220}, visible: true},
		{name: "renderer-larger-than-window", spawn: self, child: oversized, visible: true},
		{name: "sandboxed-renderer", spawn: self, child: fits, sandbox: true, visible: true},
		{name: "sandboxed-other-app", spawn: foreign, child: fits, sandbox: true},
		{name: "firefox-renderer", surface: firefoxRendererClass, spawn: self, child: fits, sandbox: true, visible: true},
		{name: "firefox-other-app", surface: firefoxRendererClass, spawn: foreign, child: fits, sandbox: true},
		{name: "firefox-other-creator", outside: true, class: firefoxRendererClass, child: fits},
		{name: "same-app-other-creator", outside: true, class: chromiumRendererClass, child: fits},
		{name: "other-app-renderer", spawn: foreign, child: fits},
		{name: "same-app-unknown-surface", outside: true, class: "DotwayQAUnknownSurface", child: fits},
		{name: "capture-protected-window", spawn: self, child: fits, protected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &originFixture{t: t, events: make(chan originFixtureEvent, 16), pids: map[int]bool{}}
			if tc.surface == "" {
				tc.surface = chromiumRendererClass
			}
			f.start(self, originFixtureSpec{Role: "owner", Class: "DotwayQAOriginOwner", Bounds: place, Spawn: tc.spawn, Surface: tc.surface, Child: tc.child, Protected: tc.protected, Sandbox: tc.sandbox})
			owner := f.wait("owner")
			if tc.outside {
				f.start(self, originFixtureSpec{Role: "renderer", Class: tc.class, Parent: owner.HWND, Bounds: tc.child})
			}
			renderer := f.wait("renderer")
			if owner.PID == renderer.PID {
				t.Fatal("fixture did not cross a process boundary")
			}
			if tc.sandbox {
				if old, _, err := user32.NewProc("SetParent").Call(renderer.HWND, owner.HWND); old == 0 {
					t.Fatal(winError("SetParent", err))
				}
			}
			time.Sleep(250 * time.Millisecond)
			w := f.describe(owner.HWND, renderer.HWND)
			if tc.sandbox {
				f.checkSandboxed(owner.HWND, renderer.HWND)
			}
			granted := func(c Window) bool { return c.Controllable && c.ScopeID == w.scope }
			content := w.client.Intersect(w.child)
			f.checkForeground()

			shot, err := f.capture(w.rect, granted)
			if err != nil {
				// A protected window may refuse to render at all.
				if tc.protected && errors.Is(err, ErrCaptureInvalid) {
					t.Logf("no image: %v", err)
					return
				}
				t.Fatal(err)
			}
			f.save(tc.name, shot)
			exact, black, other := f.compare(shot, w.rect, w, image.Rectangle{})
			t.Logf("renderer samples exact=%d black=%d other=%d report=%+v", exact, black, other, shot.report)
			if !tc.visible {
				if exact != 0 || other != 0 || black == 0 || shot.report.ChildSurface < content.Dx()*content.Dy() {
					t.Fatal("an unproven surface was not fully masked and reported")
				}
				f.checkForeground()
				return
			}
			if exact == 0 || black != 0 || other != 0 || shot.report.ChildSurface != 0 || shot.report.Outside != 0 {
				t.Fatal("the window's own content was not captured exactly")
			}
			for range 9 {
				again, err := f.capture(w.rect, granted)
				if err != nil {
					t.Fatal(err)
				}
				if e, b, o := f.compare(again, w.rect, w, image.Rectangle{}); e != exact || b != 0 || o != 0 {
					t.Fatalf("repeat differs: exact=%d black=%d other=%d", e, b, o)
				}
			}
			f.checkRevocation(w, granted)
			f.checkOverlap(foreign, w, granted)
			f.checkForeground()
		})
	}
}

// Withdraw the grant before every single check in turn. No step may be the
// last one that matters: the content must never come back after a refusal.
func (f *originFixture) checkRevocation(w originWindow, granted func(Window) bool) {
	f.t.Helper()
	calls := 0
	if _, err := f.capture(w.rect, func(c Window) bool { calls++; return granted(c) }); err != nil {
		f.t.Fatal(err)
	}
	refused, masked := 0, 0
	for limit := 0; limit < min(calls, 40); limit++ {
		n := 0
		var report CaptureReport
		img, err := winDesktop{}.CaptureScoped(WithCaptureReport(f.t.Context(), &report), w.rect, func(c Window) bool {
			n++
			return n <= limit && granted(c)
		})
		if n <= limit {
			continue // the capture stopped early because the desktop changed
		}
		if err != nil {
			if img != nil {
				f.t.Fatal("pixels returned with a refusal")
			}
			refused++
			continue
		}
		if exact, _, other := f.compare(originShot{img: img.(*image.RGBA)}, w.rect, w, image.Rectangle{}); exact != 0 || other != 0 {
			f.t.Fatalf("content returned after the grant was withdrawn at check %d", limit+1)
		}
		masked++
	}
	f.t.Logf("revocation points: checks=%d refused=%d masked=%d", calls, refused, masked)
	if refused+masked == 0 {
		f.t.Fatal("no revocation point was exercised")
	}
}

// Another application over part of the window hides exactly that part.
func (f *originFixture) checkOverlap(foreign string, w originWindow, granted func(Window) bool) {
	f.t.Helper()
	cover := image.Rectangle{Min: w.client.Min.Add(image.Pt(30, 24)), Max: w.client.Min.Add(image.Pt(190, 120))}
	stop := f.start(foreign, originFixtureSpec{Role: "decoy", Class: "DotwayQADecoy", Bounds: BoundsOf(cover)})
	f.wait("decoy")
	time.Sleep(200 * time.Millisecond)
	shot, err := f.capture(w.rect, granted)
	if err != nil {
		f.t.Fatal(err)
	}
	f.save(filepath.Base(f.t.Name())+"-covered", shot)
	for y := cover.Min.Y; y < cover.Max.Y; y++ {
		for x := cover.Min.X; x < cover.Max.X; x++ {
			if shot.img.RGBAAt(x-w.rect.Min.X, y-w.rect.Min.Y) != (color.RGBA{0, 0, 0, 255}) {
				f.t.Fatalf("pixel under the other application at %d,%d is not masked", x, y)
			}
		}
	}
	exact, black, other := f.compare(shot, w.rect, w, cover)
	f.t.Logf("covered: exact=%d black=%d other=%d report=%+v", exact, black, other, shot.report)
	if exact == 0 || black != 0 || other != 0 || shot.report.Outside != cover.Dx()*cover.Dy() || shot.report.ChildSurface != 0 {
		f.t.Fatal("overlap masked too much or too little")
	}
	stop()
}

var originInventoryCallback = windows.NewCallback(func(hwnd uintptr, list *[]uintptr) uintptr {
	*list = append(*list, hwnd)
	return 1
})

// TestNativeRendererOriginInventory applies the product decision to the real
// windows on this PC. It reads process and window metadata only: no pixels, no
// titles, no input and no focus change. Hidden windows are included because
// the origin of a renderer does not depend on visibility.
func TestNativeRendererOriginInventory(t *testing.T) {
	if os.Getenv(originQA) != "1" {
		t.Skip("set " + originQA + "=1 to list renderer origin metadata")
	}
	end, err := beginWindows(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	var top []uintptr
	enumWindows.Call(originInventoryCallback, uintptr(unsafe.Pointer(&top)))
	type row struct {
		app, renderer, decision string
		created                 bool
		windowHigh, childHigh   bool
		origin                  rendererOrigin
	}
	seen := map[row]int{}
	for _, hwnd := range top {
		w, err := describeWindowsWindow(hwnd, false)
		if err != nil {
			continue
		}
		var children []uintptr
		enumChildWindows.Call(hwnd, originInventoryCallback, uintptr(unsafe.Pointer(&children)))
		for _, child := range children {
			class := windowsClassName(child)
			if !slices.Contains(rendererClasses, class) {
				continue
			}
			c, err := describeWindowsWindow(child, false)
			if err != nil || c.PID == w.PID {
				continue
			}
			origin := windowsRendererOrigin(windowsScopeLayer{hwnd: hwnd, window: w}, foreignChildEntry{hwnd: child, pid: uint32(c.PID)})
			r := row{app: w.ProcessName, renderer: c.ProcessName, decision: "masked", created: origin.spawnedBy(w), windowHigh: w.Elevated, childHigh: c.Elevated, origin: origin}
			if independentlyApprovedRenderer(w, c, class, origin, func(x Window) bool { return x.Controllable && x.ScopeID == w.ScopeID }) {
				r.decision = "own content"
			}
			seen[r]++
		}
	}
	for r, n := range seen {
		t.Logf("%s: renderer=%s decision=%q windows=%d created_by_window=%t window_elevated=%t renderer_elevated=%t direct=%t same_user=%t capturable=%t",
			r.app, r.renderer, r.decision, n, r.created, r.windowHigh, r.childHigh, r.origin.attached, r.origin.sameUser, r.origin.capturable)
	}
}
