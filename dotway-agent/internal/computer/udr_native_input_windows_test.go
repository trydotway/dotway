package computer

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"

	"dotway.dev/agent/internal/desktopruntime"
	"golang.org/x/sys/windows"
)

// T011-125/148: the Windows input adapter through the portable runtime. The
// fixture needs the foreground, so the test runs only when nobody used the PC
// for a while, sends events to its own window only, stops when the pointer or
// the foreground is taken away, and restores both at the end.
//
//	DOTWAY_UDR_NATIVE_INPUT=1 <binary> -test.v -test.run '^TestUDRNativeInput$'
const (
	udrInputChildEnv = "DOTWAY_UDR_INPUT_CHILD"
	udrInputEnv      = "DOTWAY_UDR_NATIVE_INPUT"
	udrInputIdle     = 2 * time.Minute
)

type udrInputEventRecord struct {
	Message uint32
	Key     uint32
	Data    int32
	X, Y    int
}

var udrInputEvents []udrInputEventRecord

func init() {
	if os.Getenv(udrInputChildEnv) == "1" {
		runtime.LockOSThread()
		if err := udrInputMain(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
}

func udrInputProc(hwnd uintptr, message uint32, wparam, lparam uintptr) uintptr {
	switch message {
	case 0x201, 0x202, 0x203, 0x204, 0x205, 0x200: // mouse move and buttons
		point := fixtureWinPoint{int32(int16(lparam)), int32(int16(lparam >> 16))}
		user32.NewProc("ClientToScreen").Call(hwnd, uintptr(unsafe.Pointer(&point)))
		udrInputEvents = append(udrInputEvents, udrInputEventRecord{Message: message, X: int(point.X), Y: int(point.Y)})
		return 0
	case 0x20A, 0x20E: // vertical and horizontal wheel: screen coordinates
		udrInputEvents = append(udrInputEvents, udrInputEventRecord{Message: message, Data: int32(int16(wparam >> 16)), X: int(int16(lparam)), Y: int(int16(lparam >> 16))})
		return 0
	case 0x100, 0x101, 0x104, 0x105, 0x102: // key down/up, system key down/up, char
		udrInputEvents = append(udrInputEvents, udrInputEventRecord{Message: message, Key: uint32(wparam)})
		return 0
	}
	result, _, _ := user32.NewProc("DefWindowProcW").Call(hwnd, uintptr(message), wparam, lparam)
	return result
}

func udrInputMain() error {
	end, err := beginWindows(context.Background())
	if err != nil {
		return err
	}
	defer end()
	name, _ := windows.UTF16PtrFromString("DotwayUDRInputFixture")
	instance, _, _ := kernel.NewProc("GetModuleHandleW").Call(0)
	brush, _, _ := gdi32.NewProc("CreateSolidBrush").Call(0x00606060)
	class := fixtureWinClass{style: 8, proc: windows.NewCallback(udrInputProc), instance: instance, background: brush, name: name} // CS_DBLCLKS
	class.size = uint32(unsafe.Sizeof(class))
	if id, _, err := user32.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&class))); id == 0 {
		return winError("RegisterClassExW", err)
	}
	hwnd, _, err := createWindowW.Call(8, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(name)), 0x00ca0000, 80, 80, 520, 360, 0, 0, instance, 0)
	if hwnd == 0 {
		return winError("CreateWindowExW", err)
	}
	defer destroyWindow.Call(hwnd)
	user32.NewProc("ShowWindow").Call(hwnd, 5)
	user32.NewProc("SetForegroundWindow").Call(hwnd)
	commands := make(chan byte)
	go func() {
		defer close(commands)
		in := bufio.NewReader(os.Stdin)
		for {
			b, err := in.ReadByte()
			if err != nil {
				return
			}
			commands <- b
		}
	}()
	pump := func() {
		var message fixtureWinMessage
		for {
			if ok, _, _ := user32.NewProc("PeekMessageW").Call(uintptr(unsafe.Pointer(&message)), 0, 0, 0, 1); ok == 0 {
				return
			}
			user32.NewProc("TranslateMessage").Call(uintptr(unsafe.Pointer(&message)))
			user32.NewProc("DispatchMessageW").Call(uintptr(unsafe.Pointer(&message)))
		}
	}
	reply := func() error {
		var client winRect
		user32.NewProc("GetClientRect").Call(hwnd, uintptr(unsafe.Pointer(&client)))
		origin := fixtureWinPoint{}
		user32.NewProc("ClientToScreen").Call(hwnd, uintptr(unsafe.Pointer(&origin)))
		at := client.image().Add(image.Pt(int(origin.X), int(origin.Y)))
		err := json.NewEncoder(os.Stdout).Encode(map[string]any{"client": BoundsOf(at), "events": udrInputEvents})
		udrInputEvents = nil
		return err
	}
	pump()
	if err := reply(); err != nil {
		return err
	}
	for {
		select {
		case b, open := <-commands:
			if !open {
				return nil
			}
			if b == 'H' {
				user32.NewProc("ShowWindow").Call(hwnd, 6)
			}
			for quiet := time.Now(); time.Since(quiet) < 60*time.Millisecond; time.Sleep(5 * time.Millisecond) {
				pump()
			}
			if err := reply(); err != nil {
				return err
			}
		case <-time.After(5 * time.Millisecond):
			pump()
		}
	}
}

// udrDisplayClient exposes one real display to the runtime without a worker.
type udrDisplayClient struct{ bounds image.Rectangle }

func (c udrDisplayClient) Probe(context.Context) (desktopruntime.WorkerProbe, error) {
	return desktopruntime.WorkerProbe{Backend: "gdi", Ready: true}, nil
}
func (c udrDisplayClient) Enumerate(context.Context, desktopruntime.WorkerEnumerateRequest) (desktopruntime.WorkerEnumerateResponse, error) {
	return desktopruntime.WorkerEnumerateResponse{WorkerGeneration: 1, SessionGeneration: 1, Targets: []desktopruntime.WorkerTarget{{
		Token: "display", Kind: "display", Bounds: rectToRuntime(c.bounds), Primary: true, ScaleX: 1, ScaleY: 1, TopologyGeneration: 1,
	}}}, nil
}
func (c udrDisplayClient) Capture(ctx context.Context, req desktopruntime.WorkerCaptureRequest) (desktopruntime.NativeFrame, error) {
	area := c.bounds
	if req.Region != nil {
		area = runtimeRect(*req.Region)
	}
	img, err := captureWindows(ctx, &area, true)
	if err != nil {
		return desktopruntime.NativeFrame{}, err
	}
	rgba := img.(*image.RGBA)
	return desktopruntime.NativeFrame{
		TargetID: req.Token, SessionGeneration: 1, TopologyGeneration: 1, Bounds: rectToRuntime(area),
		Width: area.Dx(), Height: area.Dy(), Stride: rgba.Stride, Pixels: rgba.Pix, Format: desktopruntime.PixelRGBA8,
		ColorSpace: desktopruntime.ColorSRGB, CapturedAt: time.Now(), Initialized: true,
	}, nil
}
func (c udrDisplayClient) Close(context.Context) error { return nil }

func windowsIdleTime() time.Duration {
	info := struct{ size, tick uint32 }{size: 8}
	user32.NewProc("GetLastInputInfo").Call(uintptr(unsafe.Pointer(&info)))
	now, _, _ := kernel.NewProc("GetTickCount").Call()
	return time.Duration(uint32(now)-info.tick) * time.Millisecond
}

func TestUDRNativeInput(t *testing.T) {
	if os.Getenv(udrInputEnv) != "1" {
		t.Skip("set DOTWAY_UDR_NATIVE_INPUT=1 on the authorized Windows fixture")
	}
	if idle := windowsIdleTime(); idle < udrInputIdle {
		t.Skipf("the PC is in use (idle for %s); input fixtures wait for %s", idle.Round(time.Second), udrInputIdle)
	}
	ctx := t.Context()
	desktop := winDesktop{}
	previous, _, _ := foregroundWindow.Call()
	var pointerBefore fixtureWinPoint
	getCursorPosition.Call(uintptr(unsafe.Pointer(&pointerBefore)))
	t.Cleanup(func() {
		setCursor.Call(uintptr(pointerBefore.X), uintptr(pointerBefore.Y))
		user32.NewProc("SetForegroundWindow").Call(previous)
	})

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self)
	cmd.Env = append(os.Environ(), udrInputChildEnv+"=1")
	cmd.Stderr = os.Stderr
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(); _ = cmd.Wait() })
	replies := json.NewDecoder(out)
	var client image.Rectangle
	collect := func(command byte) []udrInputEventRecord {
		t.Helper()
		if command != 0 {
			if _, err := in.Write([]byte{command}); err != nil {
				t.Fatal(err)
			}
		}
		var reply struct {
			Client Bounds
			Events []udrInputEventRecord
		}
		if err := replies.Decode(&reply); err != nil {
			t.Fatal(err)
		}
		client = reply.Client.rectangle()
		return reply.Events
	}
	collect(0)
	foreground := func() bool {
		hwnd, _, _ := foregroundWindow.Call()
		var pid uint32
		windowThreadProcess.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		return pid == uint32(cmd.Process.Pid)
	}
	for start := time.Now(); !foreground(); time.Sleep(20 * time.Millisecond) {
		if time.Since(start) > 3*time.Second {
			t.Fatal("fixture did not get the foreground; no input was sent")
		}
	}
	collect('E')

	displays, err := desktop.Displays(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var display image.Rectangle
	for _, d := range displays {
		if client.In(d.Bounds.rectangle()) {
			display = d.Bounds.rectangle()
		}
	}
	// The fence is the safety net of the fixture: nothing is dispatched unless
	// the fixture still has the foreground.
	var deny error
	var fenceAt func(desktopruntime.FenceCheck) error
	fence := func(_ context.Context, check desktopruntime.FenceCheck) error {
		if deny != nil {
			return deny
		}
		if !foreground() {
			return &desktopruntime.Error{Category: "SCOPE_DENIED", Message: "fixture lost the foreground"}
		}
		if fenceAt != nil {
			return fenceAt(check)
		}
		return nil
	}
	rt, err := desktopruntime.Open(ctx, desktopruntime.Config{
		Mode: "auto", DefaultTimeout: 2 * time.Second, MaxPixels: MaxCapturePixels,
		CaptureClient: udrDisplayClient{display}, InputBackend: NewWindowsUDRInputBackend(), InputFence: fence,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	targets, err := rt.Targets(ctx, desktopruntime.TargetQuery{})
	if err != nil || len(targets) != 1 {
		t.Fatalf("targets=%v err=%v", targets, err)
	}
	region := rectToRuntime(client)
	frame, err := rt.Capture(ctx, desktopruntime.CaptureRequest{
		TargetID: targets[0].ID, Region: &region, Output: desktopruntime.Output{MaxWidth: client.Dx() / 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	ac := desktopruntime.InputActionContext{
		TargetID: targets[0].ID, FrameID: frame.FrameID, SessionGeneration: 1, TopologyGeneration: 1,
	}
	// Points are image coordinates of a frame that is scaled to half size.
	screen := func(p desktopruntime.InputPoint) image.Point {
		x, y, ok := desktopruntime.MapImagePoint(region, frame.OutputWidth, frame.OutputHeight, p.X, p.Y)
		if !ok {
			t.Fatalf("point %v is outside the frame", p)
		}
		return image.Pt(x, y)
	}
	held := func() []string {
		var out []string
		for name, vk := range map[string]uintptr{"left": 1, "right": 2, "middle": 4, "shift": 0x10, "ctrl": 0x11, "alt": 0x12, "meta": 0x5b} {
			if state, _, _ := getAsyncKeyState.Call(vk); state&0x8000 != 0 {
				out = append(out, name)
			}
		}
		slices.Sort(out)
		return out
	}
	completed := func(name string, receipt desktopruntime.InputReceipt, err error) {
		t.Helper()
		if err != nil || receipt.Phase != "sequence_completed" || len(held()) != 0 {
			t.Fatalf("%s: receipt=%+v err=%v held=%v", name, receipt, err, held())
		}
	}
	only := func(events []udrInputEventRecord, messages ...uint32) []udrInputEventRecord {
		var out []udrInputEventRecord
		for _, e := range events {
			if slices.Contains(messages, e.Message) {
				out = append(out, e)
			}
		}
		return out
	}

	wrong := 0
	var moves []time.Duration
	for i := 0; i < 50; i++ {
		p := desktopruntime.InputPoint{X: 10 + (i*37)%(frame.OutputWidth-20), Y: 10 + (i*23)%(frame.OutputHeight-20)}
		started := time.Now()
		receipt, err := rt.Move(ctx, desktopruntime.MoveInputRequest{Context: ac, Point: p})
		moves = append(moves, time.Since(started))
		completed("move", receipt, err)
		end, err := beginWindows(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var cursor fixtureWinPoint
		getCursorPosition.Call(uintptr(unsafe.Pointer(&cursor)))
		end()
		if image.Pt(int(cursor.X), int(cursor.Y)) != screen(p) {
			wrong++
		}
	}
	collect('E')
	evidence(t, "input_move", map[string]any{"samples": 50, "wrong_pixel": wrong, "latency": udrStats(moves), "client": BoundsOf(client)})
	if wrong != 0 {
		t.Fatalf("%d of 50 pointer moves missed the exact pixel", wrong)
	}

	at := desktopruntime.InputPoint{X: 60, Y: 40}
	for _, tc := range []struct {
		button string
		count  int
		want   []uint32
	}{{"left", 1, []uint32{0x201, 0x202}}, {"right", 1, []uint32{0x204, 0x205}}, {"left", 2, []uint32{0x201, 0x202, 0x203, 0x202}}} {
		time.Sleep(700 * time.Millisecond) // do not join the previous click
		receipt, err := rt.Click(ctx, desktopruntime.ClickInputRequest{Context: ac, Point: at, Button: tc.button, Count: tc.count})
		completed("click", receipt, err)
		got := only(collect('E'), 0x201, 0x202, 0x203, 0x204, 0x205)
		if len(got) != len(tc.want) {
			t.Fatalf("%s x%d: events=%+v", tc.button, tc.count, got)
		}
		for i, e := range got {
			if e.Message != tc.want[i] || image.Pt(e.X, e.Y) != screen(at) {
				t.Fatalf("%s x%d: event %d is %+v, want message %x at %v", tc.button, tc.count, i, e, tc.want[i], screen(at))
			}
		}
	}
	receipt, err := rt.Scroll(ctx, desktopruntime.ScrollInputRequest{Context: ac, Point: at, DX: 1, DY: -2})
	completed("scroll", receipt, err)
	wheel := only(collect('E'), 0x20A, 0x20E)
	total := map[uint32]int32{}
	for _, e := range wheel {
		total[e.Message] += e.Data
	}
	if total[0x20A] != -240 || total[0x20E] != 120 {
		t.Fatalf("wheel=%v events=%+v", total, wheel)
	}
	to := desktopruntime.InputPoint{X: 160, Y: 110}
	receipt, err = rt.Drag(ctx, desktopruntime.DragInputRequest{Context: ac, From: at, To: to, Button: "left", Steps: 8, Duration: 80 * time.Millisecond})
	completed("drag", receipt, err)
	drag := only(collect('E'), 0x201, 0x202)
	if len(drag) != 2 || image.Pt(drag[0].X, drag[0].Y) != screen(at) || image.Pt(drag[1].X, drag[1].Y) != screen(to) {
		t.Fatalf("drag=%+v", drag)
	}
	evidence(t, "input_pointer", map[string]any{"left": true, "right": true, "double": true, "scroll": total, "drag": true})

	receipt, err = rt.Key(ctx, desktopruntime.KeyInputRequest{Context: ac, Chord: desktopruntime.KeyChord{Key: "a", Modifiers: []string{"ctrl", "shift"}}})
	completed("chord", receipt, err)
	var chord []uint32
	for _, e := range only(collect('E'), 0x100, 0x101) {
		chord = append(chord, e.Message<<16|e.Key)
	}
	if want := []uint32{0x100<<16 | 0x11, 0x100<<16 | 0x10, 0x100<<16 | 'A', 0x101<<16 | 'A', 0x101<<16 | 0x10, 0x101<<16 | 0x11}; !slices.Equal(chord, want) {
		t.Fatalf("chord=%x want=%x", chord, want)
	}
	const text = "Tiếng Việt 中 👋 a+b"
	started := time.Now()
	receipt, err = rt.TypeText(ctx, desktopruntime.TypeTextInputRequest{Context: ac, Text: text})
	typing := time.Since(started)
	completed("text", receipt, err)
	var units []uint16
	for _, e := range only(collect('E'), 0x102) {
		units = append(units, uint16(e.Key))
	}
	if got := string(utf16.Decode(units)); got != text {
		t.Fatalf("typed %q, want %q", got, text)
	}
	evidence(t, "input_keyboard", map[string]any{"chord": true, "unicode_text": true, "runes": len([]rune(text)), "typing_us": typing.Microseconds()})

	// Stop in the middle of a drag: the button must not stay down.
	fenceAt = func(check desktopruntime.FenceCheck) error {
		if check.ActionKind == "drag" && check.SequenceIndex >= 4 {
			return &desktopruntime.Error{Category: "STOPPED", Message: "fixture stop"}
		}
		return nil
	}
	receipt, err = rt.Drag(ctx, desktopruntime.DragInputRequest{Context: ac, From: at, To: to, Button: "left", Steps: 8})
	fenceAt = nil
	stopped := only(collect('E'), 0x201, 0x202)
	if err == nil || receipt.Phase != "outcome_unknown" || receipt.Cleanup != "complete" || len(held()) != 0 || len(stopped) != 2 {
		t.Fatalf("stopped drag: receipt=%+v err=%v held=%v events=%+v", receipt, err, held(), stopped)
	}
	// A modifier that is already down is the user's: refuse and leave it.
	submitWindows([]winInput{virtualKeyInput(0x11, false)})
	receipt, err = rt.Click(ctx, desktopruntime.ClickInputRequest{Context: ac, Point: at, Button: "left", Count: 1})
	conflictHeld := held()
	submitWindows([]winInput{virtualKeyInput(0x11, true)})
	conflict := only(collect('E'), 0x201, 0x202)
	var typed *desktopruntime.Error
	if !errors.As(err, &typed) || typed.Category != "INPUT_CONFLICT" || receipt.Phase != "blocked_before_send" ||
		!slices.Equal(conflictHeld, []string{"ctrl"}) || len(conflict) != 0 {
		t.Fatalf("conflict: receipt=%+v err=%v held=%v events=%+v", receipt, err, conflictHeld, conflict)
	}
	// Stop before dispatch, then a window that lost the foreground.
	deny = &desktopruntime.Error{Category: "STOPPED", Message: "fixture stop"}
	receipt, err = rt.TypeText(ctx, desktopruntime.TypeTextInputRequest{Context: ac, Text: "x"})
	deny = nil
	if err == nil || receipt.Phase != "blocked_before_send" || len(only(collect('E'), 0x100, 0x102, 0x201)) != 0 {
		t.Fatalf("stopped before dispatch: receipt=%+v err=%v", receipt, err)
	}
	collect('H')
	receipt, err = rt.Click(ctx, desktopruntime.ClickInputRequest{Context: ac, Point: at, Button: "left", Count: 1})
	if err == nil || receipt.Phase != "blocked_before_send" || len(only(collect('E'), 0x201, 0x202)) != 0 {
		t.Fatalf("foreground lost: receipt=%+v err=%v", receipt, err)
	}
	evidence(t, "input_safety", map[string]any{
		"stopped_drag_released": true, "user_modifier_kept": true, "stop_before_dispatch_events": 0, "foreground_lost_events": 0, "held_after": held(),
	})
}
