package tools

import (
	"bufio"
	"encoding/json"
	"fmt"
	"image"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"dotway.dev/agent/internal/computer"
)

// T807 / NFR-001 "one action + settle" and T902 end-to-end invoke on a real
// Windows desktop. The fixture is a Dotway-owned child window: a click flips
// its client colour immediately, and its button reports a UIA invoke. No other
// application receives input. Opt-in only:
//
//	DOTWAY_NATIVE_SETTLE_QA=1 go test -run TestNativeWindowsActionSettle -v ./internal/tools/
//
// With DOTWAY_NATIVE_FIXTURE_UIA_INVOKE_EXPOSE=1 the same run also qualifies
// desktop.find_elements + desktop_use invoke through the production path.
const (
	nativeSettleQA       = "DOTWAY_NATIVE_SETTLE_QA"
	nativeSettleChildEnv = "DOTWAY_NATIVE_SETTLE_CHILD"
	nativeSettleTitle    = "Dotway action settle fixture"
	nativeSettleButton   = "Dotway settle invoke"
	nativeSettleButtonID = 611
	nativeSettleWarmups  = 3
	nativeSettleSamples  = 20
)

type nativeSettleEvent struct {
	Kind   string          `json:"kind"`
	Window computer.Bounds `json:"window"`
	Point  image.Point     `json:"point"`
}

var (
	settleUser32 = windows.NewLazySystemDLL("user32.dll")
	settleGDI32  = windows.NewLazySystemDLL("gdi32.dll")
	settleKernel = windows.NewLazySystemDLL("kernel32.dll")

	settleDefProc    = settleUser32.NewProc("DefWindowProcW")
	settleFillRect   = settleUser32.NewProc("FillRect")
	settleClientRect = settleUser32.NewProc("GetClientRect")
	settleInvalidate = settleUser32.NewProc("InvalidateRect")
)

type settleWinClass struct {
	size, style                        uint32
	proc                               uintptr
	classExtra, windowExtra            int32
	instance, icon, cursor, background uintptr
	menu, name                         *uint16
	smallIcon                          uintptr
}

type settleWinMessage struct {
	window         uintptr
	message        uint32
	wParam, lParam uintptr
	time           uint32
	point          struct{ X, Y int32 }
	private        uint32
}

var settleChild struct {
	brushes [2]uintptr
	state   int
	emit    func(nativeSettleEvent)
}

func settleWindowProc(hwnd uintptr, message uint32, wparam, lparam uintptr) uintptr {
	const wmEraseBackground, wmLeftButtonDown, wmCommand = 0x0014, 0x0201, 0x0111
	switch message {
	case wmEraseBackground:
		var rect [4]int32
		settleClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rect[0])))
		settleFillRect.Call(wparam, uintptr(unsafe.Pointer(&rect[0])), settleChild.brushes[settleChild.state%2])
		return 1
	case wmLeftButtonDown:
		settleChild.state++
		settleInvalidate.Call(hwnd, 0, 1)
		settleChild.emit(nativeSettleEvent{Kind: "click"})
		return 0
	case wmCommand:
		if wparam&0xffff == nativeSettleButtonID && (wparam>>16)&0xffff == 0 { // BN_CLICKED
			settleChild.state++
			settleInvalidate.Call(hwnd, 0, 1)
			settleChild.emit(nativeSettleEvent{Kind: "invoked"})
			return 0
		}
	}
	result, _, _ := settleDefProc.Call(hwnd, uintptr(message), wparam, lparam)
	return result
}

// TestNativeSettleFixtureWindow is the child process of the parent test; it
// only runs with DOTWAY_NATIVE_SETTLE_CHILD=1 and exits when stdin closes.
func TestNativeSettleFixtureWindow(t *testing.T) {
	if os.Getenv(nativeSettleChildEnv) != "1" {
		t.Skip("child process of TestNativeWindowsActionSettle")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	encoder := json.NewEncoder(os.Stdout)
	settleChild.emit = func(event nativeSettleEvent) { _ = encoder.Encode(event) }
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}()
	if err := runSettleFixtureWindow(); err != nil {
		t.Fatal(err)
	}
}

func runSettleFixtureWindow() error {
	// Same coordinate space as the Agent: per-monitor DPI aware (v2), so the
	// reported window and click point are physical pixels on scaled displays.
	if old, _, err := settleUser32.NewProc("SetThreadDpiAwarenessContext").Call(^uintptr(3)); old == 0 {
		return fmt.Errorf("SetThreadDpiAwarenessContext: %v", err)
	}
	createBrush := settleGDI32.NewProc("CreateSolidBrush")
	for i, rgb := range []uintptr{0x0021c822, 0x00c83c1e} {
		brush, _, err := createBrush.Call(rgb)
		if brush == 0 {
			return fmt.Errorf("CreateSolidBrush: %v", err)
		}
		settleChild.brushes[i] = brush
	}
	instance, _, err := settleKernel.NewProc("GetModuleHandleW").Call(0)
	if instance == 0 {
		return fmt.Errorf("GetModuleHandleW: %v", err)
	}
	className, _ := windows.UTF16PtrFromString("DotwaySettleFixture")
	title, _ := windows.UTF16PtrFromString(nativeSettleTitle)
	class := settleWinClass{proc: windows.NewCallback(settleWindowProc), instance: instance, name: className}
	class.size = uint32(unsafe.Sizeof(class))
	if id, _, err := settleUser32.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&class))); id == 0 {
		return fmt.Errorf("RegisterClassExW: %v", err)
	}
	createWindow := settleUser32.NewProc("CreateWindowExW")
	const style = 0x00ca0000 | 0x02000000 // caption, sysmenu, minimize box; clip children
	// Topmost: a maximized window that re-raises itself (the Windows test host EgoLite)
	// must not cover the fixture between the bind and the click hit-test.
	const topmost = 0x00000008 // WS_EX_TOPMOST
	hwnd, _, err := createWindow.Call(topmost, uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(title)),
		style, 80, 80, 640, 420, 0, 0, instance, 0)
	if hwnd == 0 {
		return fmt.Errorf("CreateWindowExW: %v", err)
	}
	buttonClass, _ := windows.UTF16PtrFromString("BUTTON")
	label, _ := windows.UTF16PtrFromString(nativeSettleButton)
	const childButton = 0x50010000 // WS_CHILD | WS_VISIBLE | WS_TABSTOP | BS_PUSHBUTTON
	if button, _, err := createWindow.Call(0, uintptr(unsafe.Pointer(buttonClass)), uintptr(unsafe.Pointer(label)),
		childButton, 20, 20, 180, 28, hwnd, nativeSettleButtonID, instance, 0); button == 0 {
		return fmt.Errorf("CreateWindowExW button: %v", err)
	}
	settleUser32.NewProc("ShowWindow").Call(hwnd, 5)
	settleUser32.NewProc("UpdateWindow").Call(hwnd)
	settleUser32.NewProc("SetForegroundWindow").Call(hwnd)
	var rect struct{ Left, Top, Right, Bottom int32 }
	if ok, _, err := settleUser32.NewProc("GetWindowRect").Call(hwnd, uintptr(unsafe.Pointer(&rect))); ok == 0 {
		return fmt.Errorf("GetWindowRect: %v", err)
	}
	origin := struct{ X, Y int32 }{}
	settleUser32.NewProc("ClientToScreen").Call(hwnd, uintptr(unsafe.Pointer(&origin)))
	settleChild.emit(nativeSettleEvent{Kind: "ready",
		Window: computer.BoundsOf(image.Rect(int(rect.Left), int(rect.Top), int(rect.Right), int(rect.Bottom))),
		Point:  image.Pt(int(origin.X)+420, int(origin.Y)+220)})
	get := settleUser32.NewProc("GetMessageW")
	translate := settleUser32.NewProc("TranslateMessage")
	dispatch := settleUser32.NewProc("DispatchMessageW")
	for {
		var message settleWinMessage
		ok, _, _ := get.Call(uintptr(unsafe.Pointer(&message)), 0, 0, 0)
		if int32(ok) <= 0 {
			return nil
		}
		translate.Call(uintptr(unsafe.Pointer(&message)))
		dispatch.Call(uintptr(unsafe.Pointer(&message)))
	}
}

type nativeSettleFixture struct {
	cmd    *exec.Cmd
	events chan nativeSettleEvent
}

func startNativeSettleFixture(t *testing.T) (*nativeSettleFixture, nativeSettleEvent) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestNativeSettleFixtureWindow$", "-test.count=1")
	cmd.Env = append(os.Environ(), nativeSettleChildEnv+"=1")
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
	fixture := &nativeSettleFixture{cmd: cmd, events: make(chan nativeSettleEvent, 128)}
	t.Cleanup(func() {
		_ = stdin.Close()
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	})
	go func() {
		defer close(fixture.events)
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			var event nativeSettleEvent
			if json.Unmarshal(scanner.Bytes(), &event) == nil && event.Kind != "" {
				fixture.events <- event
			}
		}
	}()
	return fixture, fixture.next(t, "ready", 15*time.Second)
}

func (f *nativeSettleFixture) next(t *testing.T, kind string, wait time.Duration) nativeSettleEvent {
	t.Helper()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case event, ok := <-f.events:
			if !ok {
				t.Fatalf("fixture exited while waiting for %q", kind)
			}
			if event.Kind == kind {
				return event
			}
			t.Fatalf("fixture reported %q while waiting for %q (unexpected input)", event.Kind, kind)
		case <-timer.C:
			t.Fatalf("fixture did not report %q within %v", kind, wait)
		}
	}
}

func nativeSettlePercentiles(samples []time.Duration) (time.Duration, time.Duration) {
	sorted := slices.Clone(samples)
	slices.Sort(sorted)
	return sorted[(50*len(sorted)+99)/100-1], sorted[(95*len(sorted)+99)/100-1]
}

func nativeSettleEvidence(t *testing.T, name string, fields map[string]any) {
	t.Helper()
	fields["case"] = name
	line, err := json.Marshal(fields)
	if err != nil {
		t.Fatal("cannot encode evidence")
	}
	t.Log("DOTWAY_NATIVE_EVIDENCE " + string(line))
}

func TestNativeWindowsActionSettle(t *testing.T) {
	if os.Getenv(nativeSettleQA) != "1" {
		t.Skip("set DOTWAY_NATIVE_SETTLE_QA=1 on an idle interactive Windows desktop")
	}
	fixture, ready := startNativeSettleFixture(t)
	backend := computer.New()
	if backend == nil {
		t.Fatal("no native Windows backend")
	}
	v := &visionRuntime{backend: backend, scopes: deviceGrant{}}
	v.calls = make(chan struct{}, 1)
	v.watches = make(map[desktopActor]*desktopWatch)
	ctx := t.Context()

	// Bind the fixture as the foreground window before any input. Windows'
	// foreground lock can refuse the child's own SetForegroundWindow, so use
	// the production activation path on the fixture executable only.
	if apps, ok := backend.(computer.AppController); ok {
		if w, err := backend.ActiveWindow(ctx); err != nil || w.Title != nativeSettleTitle {
			_, _ = apps.Activate(ctx, computer.AppTarget{App: filepath.Base(os.Args[0])})
		}
	}
	var owner computer.Window
	deadline := time.Now().Add(5 * time.Second)
	for {
		w, err := backend.ActiveWindow(ctx)
		if err == nil && w.Title == nativeSettleTitle && w.PID == fixture.cmd.Process.Pid && w.Bounds == ready.Window {
			owner = w
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("fixture window is not in front: %+v / %v", w, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if hit, err := backend.(computer.ScopeIdentityDesktop).WindowAt(ctx, ready.Point); err != nil || hit.WindowID != owner.WindowID {
		t.Fatalf("click point does not resolve to the fixture: %+v / %v", hit, err)
	}

	// Contract-2 defaults for settle: this is the action + settle KPI.
	click := map[string]any{"contract": 2, "observe": map[string]any{"mode": "none"},
		"actions": []any{map[string]any{"type": "click", "x": ready.Point.X, "y": ready.Point.Y}}}
	samples := make([]time.Duration, 0, nativeSettleSamples)
	var lastSettle map[string]any
	for i := 0; i < nativeSettleWarmups+nativeSettleSamples; i++ {
		started := time.Now()
		raw, err := v.desktopUse(ctx, click)
		elapsed := time.Since(started)
		if err != nil {
			t.Fatalf("click sample %d: %v", i, err)
		}
		response := raw.(map[string]any)
		state := response["structuredContent"].(map[string]any)
		receipts, _ := state["receipts"].([]map[string]any)
		if response["isError"] == true || len(receipts) != 1 {
			t.Fatalf("click sample %d failed: %#v", i, state)
		}
		receipt := receipts[0]
		settled, _ := receipt["settle"].(map[string]any)
		if receipt["phase"] != phaseSettled || receipt["input_dispatched"] != true ||
			settled["settled"] != true || settled["changed"] != true {
			t.Fatalf("click sample %d did not settle a visible change: %#v", i, receipt)
		}
		fixture.next(t, "click", 2*time.Second)
		lastSettle = settled
		if i >= nativeSettleWarmups {
			samples = append(samples, elapsed)
		}
	}
	p50, p95 := nativeSettlePercentiles(samples)
	captureBackend, damage := "unknown", "unknown"
	if reporter, ok := backend.(computer.CaptureFeatureReporter); ok {
		captureBackend, damage = reporter.CaptureFeatures(ctx)
	}
	nativeSettleEvidence(t, "nfr001_windows_action_settle", map[string]any{
		"capture_backend": captureBackend, "damage_signal": damage,
		"warmups": nativeSettleWarmups, "samples": nativeSettleSamples,
		"action_settle_p50_us": p50.Microseconds(), "action_settle_p95_us": p95.Microseconds(),
		"target_p50_us": (250 * time.Millisecond).Microseconds(), "meets_target": p50 <= 250*time.Millisecond,
		"last_settle": lastSettle, "window": owner.Bounds,
	})
	t.Logf("NFR-001 native Windows click+settle p50=%s p95=%s backend=%s damage=%s", p50, p95, captureBackend, damage)

	if _, ok := backend.(computer.SemanticInvoker); !ok {
		t.Log("semantic invoke is not exposed; set DOTWAY_NATIVE_FIXTURE_UIA_INVOKE_EXPOSE=1 to qualify T902 end to end")
		return
	}
	nativeSettleInvoke(t, v, fixture)
}

// nativeSettleInvoke qualifies the production find_elements -> invoke path and
// its refusal of a stale reference, on the fixture's own button only.
func nativeSettleInvoke(t *testing.T, v *visionRuntime, fixture *nativeSettleFixture) {
	t.Helper()
	ctx := t.Context()
	find := func() string {
		raw, err := v.desktopFindElements(ctx, map[string]any{"role": "button", "name": nativeSettleButton, "limit": 4, "max_depth": 6})
		if err != nil {
			t.Fatalf("find_elements: %v", err)
		}
		state := raw.(map[string]any)["structuredContent"].(map[string]any)
		rows, _ := state["elements"].([]map[string]any)
		if len(rows) != 1 || rows[0]["can_invoke"] != true {
			t.Fatalf("expected one invocable fixture button, got %#v", state)
		}
		return rows[0]["element_ref"].(string)
	}
	invoke := func(ref string) (map[string]any, map[string]any) {
		raw, err := v.desktopUse(ctx, map[string]any{"contract": 2, "observe": map[string]any{"mode": "none"},
			"actions": []any{map[string]any{"type": "invoke", "element_ref": ref}}})
		if err != nil {
			t.Fatalf("invoke: %v", err)
		}
		response := raw.(map[string]any)
		state := response["structuredContent"].(map[string]any)
		receipts, _ := state["receipts"].([]map[string]any)
		if len(receipts) != 1 {
			t.Fatalf("invoke receipts: %#v", state)
		}
		return response, receipts[0]
	}
	started := time.Now()
	ref := find()
	response, receipt := invoke(ref)
	// A semantic invoke is an effect, not raw input: input_dispatched stays
	// false and effect_dispatched reports the provider call.
	if response["isError"] == true || receipt["effect_dispatched"] != true {
		t.Fatalf("invoke failed: %#v", receipt)
	}
	fixture.next(t, "invoked", 2*time.Second)
	elapsed := time.Since(started)
	invokedPhase := receipt["phase"]

	// The same reference after the invoke advanced the state epoch must be
	// refused before any effect.
	response, receipt = invoke(ref)
	if response["isError"] != true || receipt["effect_dispatched"] == true || receipt["input_dispatched"] == true {
		t.Fatalf("stale reference was not refused before dispatch: %#v", receipt)
	}
	select {
	case event := <-fixture.events:
		t.Fatalf("stale reference reached the fixture: %+v", event)
	case <-time.After(300 * time.Millisecond):
	}
	nativeSettleEvidence(t, "t902_windows_invoke_end_to_end", map[string]any{
		"find_and_invoke_ms": elapsed.Milliseconds(), "invoke_phase": invokedPhase,
		"stale_reference_refused": true, "stale_code": receipt["code"],
	})
}
