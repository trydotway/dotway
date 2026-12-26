package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"io"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"dotway.dev/agent/internal/computer"
)

// Spec014 on a real Windows desktop (AC-014-04). A Dotway-owned topmost child
// window covers the whole main display, so pictures hold nothing else and no
// input can reach another application. Pictures stay in memory.
//
//	DOTWAY_NATIVE_ACT_QA=preflight  reports whether the desktop is usable
//	DOTWAY_NATIVE_ACT_QA=1          waits until nobody uses the PC, then runs
//
// The run ends as soon as somebody touches the mouse or keyboard.
const (
	nativeActQA    = "DOTWAY_NATIVE_ACT_QA"
	nativeActIdle  = "DOTWAY_NATIVE_ACT_IDLE_S"
	nativeActChild = "DOTWAY_NATIVE_ACT_CHILD"
	nativeActTitle = "Dotway desktop_act test window"
)

type actWinEvent struct {
	Kind  string `json:"kind"`
	X     int    `json:"x,omitempty"`
	Y     int    `json:"y,omitempty"`
	Value int    `json:"value,omitempty"`
	W     int    `json:"w,omitempty"`
	H     int    `json:"h,omitempty"`
}

func actIdle() time.Duration {
	info := struct{ size, tick uint32 }{size: 8}
	if ok, _, _ := settleUser32.NewProc("GetLastInputInfo").Call(uintptr(unsafe.Pointer(&info))); ok == 0 {
		return 0
	}
	now, _, _ := settleKernel.NewProc("GetTickCount").Call()
	return time.Duration(uint32(now)-info.tick) * time.Millisecond
}

// The child process: a window with a button, a text line and a long list.
// Everything here belongs to the window thread. Windows calls the window
// procedure again from inside its own calls, so a lock would block itself.
var actWin struct {
	w, h    int
	pressed int
	marked  bool
	text    []uint16
	offset  int
	font    uintptr
	emit    func(actWinEvent)
}

const actWinRows, actWinRow = 400, 34

func actWinPaint(hwnd uintptr) {
	user, gdi := settleUser32, settleGDI32
	var ps [128]byte
	dc, _, _ := user.NewProc("BeginPaint").Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	defer user.NewProc("EndPaint").Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	mem, _, _ := gdi.NewProc("CreateCompatibleDC").Call(dc)
	bmp, _, _ := gdi.NewProc("CreateCompatibleBitmap").Call(dc, uintptr(actWin.w), uintptr(actWin.h))
	old, _, _ := gdi.NewProc("SelectObject").Call(mem, bmp)
	defer func() {
		gdi.NewProc("SelectObject").Call(mem, old)
		gdi.NewProc("DeleteObject").Call(bmp)
		gdi.NewProc("DeleteDC").Call(mem)
	}()
	gdi.NewProc("SelectObject").Call(mem, actWin.font)
	gdi.NewProc("SetBkMode").Call(mem, 1)
	brush := gdi.NewProc("CreateSolidBrush")
	fill := func(r image.Rectangle, rgb uintptr) {
		b, _, _ := brush.Call(rgb)
		rect := [4]int32{int32(r.Min.X), int32(r.Min.Y), int32(r.Max.X), int32(r.Max.Y)}
		settleFillRect.Call(mem, uintptr(unsafe.Pointer(&rect[0])), b)
		gdi.NewProc("DeleteObject").Call(b)
	}
	out := gdi.NewProc("TextOutW")
	write := func(x, y int, text []uint16) {
		if len(text) > 0 {
			out.Call(mem, uintptr(x), uintptr(y), uintptr(unsafe.Pointer(&text[0])), uintptr(len(text)))
		}
	}
	at := func(x0, y0, x1, y1 int) image.Rectangle {
		return image.Rect(x0*actWin.w/1000, y0*actWin.h/1000, x1*actWin.w/1000, y1*actWin.h/1000)
	}
	line := func(s string) []uint16 { u, _ := windows.UTF16FromString(s); return u[:len(u)-1] }
	fill(image.Rect(0, 0, actWin.w, actWin.h), 0x00f4f2f0)
	write(actWin.w/20, actWin.h/20, line("Dotway test window. It closes by itself in about a minute, or at once when you move the mouse or press a key."))
	button := at(100, 250, 250, 350)
	fill(button, []uintptr{0x00c8641e, 0x003ca028}[actWin.pressed%2])
	if actWin.marked {
		half := button
		half.Max.Y = (button.Min.Y + button.Max.Y) / 2
		fill(half, 0x002020d0)
	}
	box := at(100, 500, 420, 560)
	fill(box, 0x00ffffff)
	write(box.Min.X+8, box.Min.Y+8, actWin.text)
	pane := at(500, 150, 960, 950)
	fill(pane, 0x00ffffff)
	for row := 0; row < actWinRows; row++ {
		y := pane.Min.Y + row*actWinRow - actWin.offset
		if y < pane.Min.Y || y+actWinRow > pane.Max.Y {
			continue
		}
		words := make([]string, 8)
		for i := range words {
			words[i] = strconv.Itoa((row*7919*(i+1) + i*104729) % 99991)
		}
		write(pane.Min.X+10, y, line(strings.Join(words, "  ")))
	}
	gdi.NewProc("BitBlt").Call(dc, 0, 0, uintptr(actWin.w), uintptr(actWin.h), mem, 0, 0, 0x00cc0020)
}

func actWinProc(hwnd uintptr, message uint32, wparam, lparam uintptr) uintptr {
	x, y := int(int16(lparam)), int(int16(lparam>>16))
	redraw := func() uintptr { settleInvalidate.Call(hwnd, 0, 0); return 0 }
	switch message {
	case 0x0014: // WM_ERASEBKGND
		return 1
	case 0x000F: // WM_PAINT
		actWinPaint(hwnd)
		return 0
	case 0x0201, 0x0203: // left button down, second click of a double click
		kind := map[uint32]string{0x0201: "down", 0x0203: "double"}[message]
		if x >= actWin.w/10 && x < actWin.w/4 && y >= actWin.h/4 && y < actWin.h*35/100 {
			actWin.pressed++
		}
		actWin.emit(actWinEvent{Kind: kind, X: x, Y: y})
		return redraw()
	case 0x0202:
		actWin.emit(actWinEvent{Kind: "up", X: x, Y: y})
		return 0
	case 0x0204:
		actWin.pressed++
		actWin.emit(actWinEvent{Kind: "right", X: x, Y: y})
		return redraw()
	case 0x0102: // WM_CHAR
		switch wparam {
		case 1, 13: // Ctrl+A or Enter starts over
			actWin.text = nil
		default:
			actWin.text = append(actWin.text, uint16(wparam))
		}
		actWin.emit(actWinEvent{Kind: "char", Value: int(wparam)})
		return redraw()
	case 0x020A: // WM_MOUSEWHEEL
		delta := int(int16(wparam >> 16))
		actWin.offset = max(0, min(actWinRows*actWinRow-actWin.h*8/10, actWin.offset-delta))
		actWin.emit(actWinEvent{Kind: "wheel", Value: delta})
		return redraw()
	case 0x8001: // the parent changes the look of the button
		actWin.marked = !actWin.marked
		actWin.emit(actWinEvent{Kind: "marked"})
		return redraw()
	}
	result, _, _ := settleDefProc.Call(hwnd, uintptr(message), wparam, lparam)
	return result
}

// onlyActWindow lets the run reach the test window and nothing else.
type onlyActWindow struct{ scope string }

func (g onlyActWindow) Allows(id string) bool { return g.scope != "" && id == g.scope }
func (onlyActWindow) Generation() uint64      { return 0 }

// actWinYield closes the window at the first real key, button or clear mouse
// movement. It looks only at whether an event was made by a program, never at
// which key it was.
func actWinYield() {
	user := settleUser32
	next := user.NewProc("CallNextHookEx")
	// The hook structs belong to Windows for the time of the call.
	flags := func(lparam uintptr, at uintptr) uint32 {
		var value uint32
		_ = windows.ReadProcessMemory(windows.CurrentProcess(), lparam+at, (*byte)(unsafe.Pointer(&value)), 4, nil)
		return value
	}
	moved, last := 0, [2]int32{}
	mouse := windows.NewCallback(func(code int32, wparam, lparam uintptr) uintptr {
		if code >= 0 {
			now := [2]int32{int32(flags(lparam, 0)), int32(flags(lparam, 4))}
			if flags(lparam, 12)&1 == 0 {
				if last != ([2]int32{}) {
					moved += desktopAbsInt(int(now[0]-last[0])) + desktopAbsInt(int(now[1]-last[1]))
				}
				if wparam != 0x0200 || moved > 12 {
					os.Exit(4)
				}
			}
			// Also after a sent move: a jitter of one pixel is measured from
			// where the pointer is now, not from where the hand last left it.
			last = now
		}
		result, _, _ := next.Call(0, uintptr(code), wparam, lparam)
		return result
	})
	keyboard := windows.NewCallback(func(code int32, wparam, lparam uintptr) uintptr {
		if code >= 0 && flags(lparam, 8)&0x10 == 0 {
			os.Exit(4)
		}
		result, _, _ := next.Call(0, uintptr(code), wparam, lparam)
		return result
	})
	instance, _, _ := settleKernel.NewProc("GetModuleHandleW").Call(0)
	for kind, callback := range map[uintptr]uintptr{14: mouse, 13: keyboard} {
		if hook, _, _ := user.NewProc("SetWindowsHookExW").Call(kind, callback, instance, 0); hook == 0 {
			os.Exit(5) // without this safeguard there is no run
		}
	}
}

// TestDesktopActWindowsChild is the window process of the parent test.
func TestDesktopActWindowsChild(t *testing.T) {
	if os.Getenv(nativeActChild) != "1" {
		t.Skip("child process of TestDesktopActOnWindows")
	}
	runtime.LockOSThread()
	encoder := json.NewEncoder(os.Stdout)
	actWin.emit = func(event actWinEvent) { _ = encoder.Encode(event) }
	time.AfterFunc(5*time.Minute, func() { os.Exit(3) })
	user := settleUser32
	if old, _, err := user.NewProc("SetThreadDpiAwarenessContext").Call(^uintptr(3)); old == 0 {
		t.Fatal(err)
	}
	metric := func(i uintptr) int { n, _, _ := user.NewProc("GetSystemMetrics").Call(i); return int(int32(n)) }
	actWin.w, actWin.h = metric(0), metric(1)
	instance, _, _ := settleKernel.NewProc("GetModuleHandleW").Call(0)
	face, _ := windows.UTF16PtrFromString("Segoe UI")
	actWin.font, _, _ = settleGDI32.NewProc("CreateFontW").Call(22, 0, 0, 0, 400, 0, 0, 0, 1, 0, 0, 4, 0, uintptr(unsafe.Pointer(face)))
	name, _ := windows.UTF16PtrFromString("DotwayActFixture")
	title, _ := windows.UTF16PtrFromString(nativeActTitle)
	class := settleWinClass{style: 8 /* CS_DBLCLKS */, proc: windows.NewCallback(actWinProc), instance: instance, name: name}
	class.size = uint32(unsafe.Sizeof(class))
	if id, _, err := user.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&class))); id == 0 {
		t.Fatal(err)
	}
	actWinYield()
	// Topmost popup over the main display.
	hwnd, _, err := user.NewProc("CreateWindowExW").Call(8, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(title)),
		0x80000000, 0, 0, uintptr(actWin.w), uintptr(actWin.h), 0, 0, instance, 0)
	if hwnd == 0 {
		t.Fatal(err)
	}
	go func() {
		commands := bufio.NewScanner(os.Stdin)
		for commands.Scan() {
			user.NewProc("PostMessageW").Call(hwnd, 0x8001, 0, 0)
		}
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0) // the parent is done or gone
	}()
	user.NewProc("ShowWindow").Call(hwnd, 5)
	user.NewProc("UpdateWindow").Call(hwnd)
	user.NewProc("SetForegroundWindow").Call(hwnd)
	actWin.emit(actWinEvent{Kind: "ready", W: actWin.w, H: actWin.h})
	for {
		var message settleWinMessage
		if ok, _, _ := user.NewProc("GetMessageW").Call(uintptr(unsafe.Pointer(&message)), 0, 0, 0); int32(ok) <= 0 {
			return
		}
		user.NewProc("TranslateMessage").Call(uintptr(unsafe.Pointer(&message)))
		user.NewProc("DispatchMessageW").Call(uintptr(unsafe.Pointer(&message)))
	}
}

type actWinFixture struct {
	mu     sync.Mutex
	events []actWinEvent
	stdin  io.Writer
	w, h   int
}

func (f *actWinFixture) take() []actWinEvent {
	time.Sleep(60 * time.Millisecond)
	f.mu.Lock()
	defer f.mu.Unlock()
	events := f.events
	f.events = nil
	return events
}

func (f *actWinFixture) kinds() string {
	names := []string{}
	for _, e := range f.take() {
		names = append(names, e.Kind)
	}
	return strings.Join(names, " ")
}

func TestDesktopActOnWindows(t *testing.T) {
	mode := os.Getenv(nativeActQA)
	if mode == "" {
		t.Skip("set DOTWAY_NATIVE_ACT_QA=1 on an interactive Windows desktop")
	}
	backend := computer.New()
	var session uint32
	_ = windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session)
	ready := backend.CheckCaptureSession(t.Context())
	displays, _ := backend.Displays(t.Context())
	t.Logf("session %d, console %d, idle %v, usable: %v, displays: %d", session, windows.WTSGetActiveConsoleSessionId(), actIdle().Round(time.Second), ready == nil, len(displays))
	for _, d := range displays {
		t.Logf("display %dx%d at %d,%d primary %v", d.Width, d.Height, d.X, d.Y, d.Primary)
	}
	if mode == "preflight" {
		if ready != nil {
			t.Logf("reason: %v", ready)
		}
		return
	}
	seconds, err := strconv.Atoi(os.Getenv(nativeActIdle))
	if err != nil || seconds < 20 {
		seconds = 90
	}
	for deadline := time.Now().Add(25 * time.Minute); actIdle() < time.Duration(seconds)*time.Second; time.Sleep(time.Second) {
		if time.Now().After(deadline) {
			t.Fatalf("somebody is using this PC (idle %v), nothing was shown", actIdle().Round(time.Second))
		}
	}
	// With no window in front, the test window takes the front by itself.
	if err := backend.CheckCaptureSession(t.Context()); err != nil && !strings.Contains(err.Error(), "no active application window") {
		t.Fatalf("the desktop cannot be used now, nothing was shown: %v", err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestDesktopActWindowsChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), nativeActChild+"=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		time.Sleep(200 * time.Millisecond)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Logf("test window ended with code %d (0 done, 4 somebody used the PC, 5 no safeguard)", cmd.ProcessState.ExitCode())
	})
	f := &actWinFixture{stdin: stdin}
	started := make(chan actWinEvent, 1)
	ctx, gone := context.WithCancel(t.Context())
	defer gone()
	go func() {
		defer gone() // nothing may be sent once the window is closed
		lines := bufio.NewScanner(stdout)
		for lines.Scan() {
			var event actWinEvent
			if json.Unmarshal(lines.Bytes(), &event) != nil {
				continue
			}
			if event.Kind == "ready" {
				started <- event
				continue
			}
			f.mu.Lock()
			f.events = append(f.events, event)
			f.mu.Unlock()
		}
	}()
	select {
	case event := <-started:
		f.w, f.h = event.W, event.H
	case <-time.After(15 * time.Second):
		t.Fatal("the test window did not open")
	}
	// Windows does not let a background program take the front. The window is
	// topmost, so the tool can click it like a person would, on an empty spot.
	time.Sleep(400 * time.Millisecond)
	hit, err := backend.(computer.ScopeIdentityDesktop).WindowAt(t.Context(), image.Pt(f.w*3/10, f.h*8/10))
	if err != nil || hit.PID != cmd.Process.Pid || hit.ScopeID == "" {
		t.Fatalf("the test window is not on top (pid %d instead of %d, %v). Nothing was sent", hit.PID, cmd.Process.Pid, err)
	}
	v := &visionRuntime{backend: backend, scopes: onlyActWindow{hit.ScopeID}, blocked: func() bool { return false }, stateRevision: func() int64 { return 1 }}
	hands := backend.(computer.HandReader)
	do := func(args map[string]any) (map[string]any, string, image.Image) {
		t.Helper()
		if ctx.Err() != nil {
			t.Fatal("somebody used the PC, so the window closed and the run stopped")
		}
		state, text, picture := actAs(t, ctx, v, args)
		if state["code"] == "USER_TOOK_CONTROL" {
			t.Fatal("somebody used the mouse or keyboard, so the run stopped")
		}
		return state, text, picture
	}
	must := func(args map[string]any) map[string]any {
		t.Helper()
		state, text, _ := do(args)
		if state["status"] != "ready" {
			t.Fatalf("%v: %s", state, text)
		}
		return state
	}
	button := func(action string) map[string]any { return map[string]any{"action": action, "x": 175, "y": 300} }
	bx, by := (175*f.w+500)/1000, (300*f.h+500)/1000

	do(nil)
	must(actStepsArg(map[string]any{"action": "click", "x": 300, "y": 800}))
	if w, err := backend.ActiveWindow(t.Context()); err != nil || w.PID != cmd.Process.Pid {
		t.Fatalf("the click did not bring the test window to the front (pid %d, %v)", w.PID, err)
	}
	_, _, picture := do(nil)
	if picture == nil || max(picture.Bounds().Dx(), picture.Bounds().Dy()) != min(1440, max(f.w, f.h)) {
		t.Fatalf("picture = %v", picture)
	}
	if r, g, b, _ := picture.At(picture.Bounds().Dx()*175/1000, picture.Bounds().Dy()*300/1000).RGBA(); r>>8 > 80 || g>>8 < 60 || b>>8 < 150 {
		t.Fatalf("the picture does not show the button: %d %d %d", r>>8, g>>8, b>>8)
	}
	f.take()

	// A click lands on the exact pixel and the pointer goes home.
	home, err := hands.Hand(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	must(actStepsArg(button("click")))
	if events := f.take(); len(events) != 2 || events[0].Kind != "down" || events[1].Kind != "up" || events[0].X != bx || events[0].Y != by || events[1].X != bx || events[1].Y != by {
		t.Fatalf("click at %d,%d arrived as %+v", bx, by, events)
	}
	if now, err := hands.Hand(t.Context()); err != nil || now.Pointer != home.Pointer {
		t.Errorf("the pointer came back to %v instead of %v (%v)", now.Pointer, home.Pointer, err)
	}
	must(actStepsArg(button("right_click")))
	if got := f.kinds(); got != "right" {
		t.Fatalf("right click arrived as %q", got)
	}
	time.Sleep(600 * time.Millisecond) // not a double click with the one before
	do(actStepsArg(button("double_click")))
	if got := f.kinds(); got != "down up double up" {
		t.Fatalf("double click arrived as %q", got)
	}

	// Text arrives complete and in order, also outside ASCII.
	const phrase = "Xin chào Dotway 123 €"
	must(actStepsArg(map[string]any{"action": "type", "text": phrase}))
	var typed []uint16
	for _, e := range f.take() {
		if e.Kind != "char" {
			t.Fatalf("typing sent %+v", e)
		}
		typed = append(typed, uint16(e.Value))
	}
	if got := windows.UTF16ToString(typed); got != phrase {
		t.Fatalf("typed %q", got)
	}
	must(actStepsArg(map[string]any{"action": "press", "text": "primary+a"}, map[string]any{"action": "type", "text": "ok"}))
	if got := f.kinds(); got != "char char char" {
		t.Fatalf("Ctrl+A and text arrived as %q", got)
	}

	// The wheel moves the list by the given distance, and only then counts.
	wheel := func(dy int) map[string]any {
		return actStepsArg(map[string]any{"action": "scroll", "x": 700, "y": 500, "dy": dy})
	}
	for _, dy := range []int{240, 360, -240} {
		must(wheel(dy))
		if events := f.take(); len(events) != 1 || events[0].Kind != "wheel" || events[0].Value != -dy {
			t.Fatalf("scroll %d arrived as %+v", dy, events)
		}
	}
	must(wheel(-360))
	if state, _, _ := do(wheel(-360)); state["code"] != "SCROLL_UNCONFIRMED" {
		t.Fatalf("scrolling past the top: %v", state)
	}
	f.take()

	// A target that changed after the picture gets no click.
	do(nil)
	_, _ = fmt.Fprintln(f.stdin, "mark")
	time.Sleep(200 * time.Millisecond)
	f.take()
	if state, _, _ := do(actStepsArg(button("click"))); state["code"] != "TARGET_CHANGED" || f.kinds() != "" {
		t.Fatalf("changed target: %v", state)
	}

	// A close-up maps back to the same pixel.
	must(actStepsArg(map[string]any{"action": "zoom", "x": 75, "y": 200, "w": 200, "h": 200}))
	must(actStepsArg(map[string]any{"action": "click", "x": 500, "y": 500}))
	if events := f.take(); len(events) != 2 || desktopAbsInt(events[0].X-bx) > 1 || desktopAbsInt(events[0].Y-by) > 1 {
		t.Fatalf("click in the close-up arrived as %+v", events)
	}
	t.Log("behaviour: pass")

	measure := func(name string, run func()) {
		times := []time.Duration{}
		for range 9 {
			begin := time.Now()
			run()
			times = append(times, time.Since(begin))
		}
		slices.Sort(times)
		t.Logf("%-42s p50 %6.1f ms  max %6.1f ms", name, float64(times[4].Microseconds())/1000, float64(times[8].Microseconds())/1000)
	}
	webp, jpeg := map[string]any{"mode": "full", "format": "webp"}, map[string]any{"mode": "full"} // JPEG 80 is the default since OD-014-02
	use := func(observe map[string]any, actions ...any) {
		result, err := v.desktopUse(ctx, map[string]any{"contract": 2, "actions": actions, "observe": observe})
		if err != nil {
			t.Fatal(err)
		}
		if state := result.(map[string]any)["structuredContent"].(map[string]any); state["status"] != "ready" {
			t.Fatalf("desktop_use: %v %v", state["status"], state["code"])
		}
	}
	seen := func(observe map[string]any) map[string]any {
		out := map[string]any{"type": "observe"}
		for k, value := range observe {
			out[k] = value
		}
		return out
	}
	none := map[string]any{"mode": "none"}
	letter, way := 0, 1
	text := func(n int) string { letter++; return strings.Repeat(string(rune('a'+letter%26)), n) }
	kind := func(n int) map[string]any { return map[string]any{"type": "type", "text": text(n)} }
	enter := map[string]any{"type": "key", "keys": "enter"}
	turn := func() int { way = -way; return way }
	px, py := f.w*7/10, f.h/2
	for _, c := range []struct {
		name string
		run  func()
	}{
		{"look, desktop_use WebP75 1280", func() { use(none, seen(webp)) }},
		{"look, desktop_use JPEG80 1280", func() { use(none, seen(jpeg)) }},
		{"look, desktop_act", func() { must(nil) }},
		{"scroll, desktop_use WebP", func() { use(webp, map[string]any{"type": "scroll", "x": px, "y": py, "dy": 3 * turn()}) }},
		{"scroll, desktop_use JPEG", func() { use(jpeg, map[string]any{"type": "scroll", "x": px, "y": py, "dy": 3 * turn()}) }},
		{"", func() { way = 1; must(nil) }},
		{"scroll, desktop_act", func() { must(wheel(-360 * turn())) }},
		{"type 20 characters, desktop_use WebP", func() { use(webp, enter, kind(20)) }},
		{"type 20 characters, desktop_use JPEG", func() { use(jpeg, enter, kind(20)) }},
		{"", func() { must(nil) }},
		{"type 20 characters, desktop_act", func() {
			must(actStepsArg(map[string]any{"action": "press", "text": "enter"}, map[string]any{"action": "type", "text": text(20)}))
		}},
	} {
		if c.name == "" {
			c.run()
			continue
		}
		measure(c.name, c.run)
	}
	t.Logf("desktop_act stages %v, view %v", must(nil)["timing_ms"], must(nil)["view"])
}
