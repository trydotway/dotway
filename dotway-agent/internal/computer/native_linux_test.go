//go:build linux && !android

package computer

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

const fixtureWidth, fixtureHeight = 640, 480

func xvfbFixture(t testing.TB) {
	t.Helper()
	if os.Getenv("DOTWAY_TEST_XVFB") != "1" {
		t.Skip("set DOTWAY_TEST_XVFB=1 to start the isolated local display fixture")
	}
	if os.Geteuid() == 0 {
		t.Fatal("Xvfb fixture requires an unprivileged test user")
	}
	xvfb, err := exec.LookPath("Xvfb")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	display := ""
	for n := 200; n < 400; n++ {
		number := strconv.Itoa(n)
		_, socketErr := os.Lstat("/tmp/.X11-unix/X" + number)
		_, lockErr := os.Lstat("/tmp/.X" + number + "-lock")
		if errors.Is(socketErr, os.ErrNotExist) && errors.Is(lockErr, os.ErrNotExist) {
			display = number
			break
		}
	}
	if display == "" {
		t.Fatal("no free isolated X display")
	}
	var cookie [16]byte
	if _, err := rand.Read(cookie[:]); err != nil {
		t.Fatal(err)
	}
	var authority bytes.Buffer
	err = binary.Write(&authority, binary.BigEndian, uint16(256))
	for _, field := range [][]byte{[]byte(host), []byte(display), []byte("MIT-MAGIC-COOKIE-1"), cookie[:]} {
		err = errors.Join(err, binary.Write(&authority, binary.BigEndian, uint16(len(field))))
		authority.Write(field)
	}
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "Xauthority")
	if err := os.WriteFile(path, authority.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "xvfb.log"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	// The fixture exercises X11 core/XTEST/XShm/XDamage only. Disable GLX so
	// host Mesa/DRI state cannot crash an otherwise isolated Xvfb process.
	cmd := exec.Command(xvfb, ":"+display, "-screen", "0", "640x480x24", "-auth", path,
		"-nolisten", "tcp", "-noreset", "-extension", "GLX")
	cmd.Stdout, cmd.Stderr = f, f
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		done := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	})
	t.Setenv("DISPLAY", ":"+display)
	t.Setenv("XAUTHORITY", path)
	t.Setenv("XDG_SESSION_TYPE", "x11")
	t.Setenv("WAYLAND_DISPLAY", "")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		x, err := openX(ctx)
		if err == nil {
			x.close()
			break
		}
		if wait(ctx, 20*time.Millisecond) != nil {
			log, _ := os.ReadFile(filepath.Join(dir, "xvfb.log"))
			t.Fatalf("isolated Xvfb failed: %v (%s)", err, log)
		}
	}
	wire, err := net.DialTimeout("unix", "/tmp/.X11-unix/X"+display, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer wire.Close()
	_ = wire.SetDeadline(time.Now().Add(time.Second))
	if conn, err := xgb.NewConnNetWithCookieHex(wire, "00000000000000000000000000000000"); err == nil {
		conn.Close()
		t.Fatal("protected Xvfb accepted a wrong authority cookie")
	}
	port, _ := strconv.Atoi(display)
	if tcp, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", 6000+port), 100*time.Millisecond); err == nil {
		tcp.Close()
		t.Fatal("isolated Xvfb TCP port is open")
	}
}

func fixtureWindow(t *testing.T, x *xClient) xproto.Window {
	t.Helper()
	conn := x.conn
	win, err := xproto.NewWindowId(conn)
	if err != nil {
		t.Fatal(err)
	}
	if err := xproto.CreateWindowChecked(conn, 0, win, x.root, 20, 21, 240, 120, 0,
		xproto.WindowClassInputOutput, 0, xproto.CwBackPixel|xproto.CwEventMask,
		[]uint32{0x2564af, xproto.EventMaskKeyPress | xproto.EventMaskKeyRelease | xproto.EventMaskButtonPress | xproto.EventMaskButtonRelease}).Check(); err != nil {
		t.Fatal(err)
	}
	title := "Dotway synthetic fixture"
	if err := xproto.ChangePropertyChecked(conn, xproto.PropModeReplace, win, xproto.AtomWmName, xproto.AtomString, 8, uint32(len(title)), []byte(title)).Check(); err != nil {
		t.Fatal(err)
	}
	if err := xproto.MapWindowChecked(conn, win).Check(); err != nil {
		t.Fatal(err)
	}
	if err := xproto.SetInputFocusChecked(conn, 1, win, 0).Check(); err != nil {
		t.Fatal(err)
	}
	return win
}

func TestX11Fixture(t *testing.T) {
	xvfbFixture(t)
	ctx := t.Context()
	x, err := openX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	fixtureWindow(t, x)
	backend := New()
	want := Bounds{Width: fixtureWidth, Height: fixtureHeight}
	displays, err := backend.Displays(ctx)
	if err != nil || len(displays) != 1 || displays[0].Bounds != want {
		t.Fatalf("displays = %+v, %v, want %+v", displays, err, want)
	}
	win, err := backend.ActiveWindow(ctx)
	if err != nil || win.Bounds != (Bounds{X: 20, Y: 21, Width: 240, Height: 120}) || win.Title != "Dotway synthetic fixture" || len(win.WindowID) != 32 {
		t.Fatalf("active window = %+v, %v", win, err)
	}
	region := image.Rect(21, 22, 31, 34)
	shot, err := backend.Capture(ctx, &region)
	if err != nil {
		t.Fatal(err)
	}
	r, g, b, a := shot.At(0, 0).RGBA()
	if r != 0x2525 || g != 0x6464 || b != 0xafaf || a != 0xffff || shot.Bounds().Size() != image.Pt(10, 12) {
		t.Fatalf("region bounds=%v RGBA=%04x,%04x,%04x,%04x", shot.Bounds(), r, g, b, a)
	}
	outside := image.Rect(-1, 0, 8, 8)
	if _, err := backend.Capture(ctx, &outside); err == nil {
		t.Fatal("negative, out-of-bounds region accepted")
	}
	if err := backend.Click(ctx, image.Pt(24, 24), "left", true); err != nil {
		t.Fatal(err)
	}
	if err := backend.Type(ctx, "Aa!", 0); err != nil {
		t.Fatal(err)
	}
	for _, want := range []byte{
		xproto.ButtonPress, xproto.ButtonRelease, xproto.ButtonPress, xproto.ButtonRelease,
		xproto.KeyPress, xproto.KeyPress, xproto.KeyRelease, xproto.KeyRelease,
		xproto.KeyPress, xproto.KeyRelease,
		xproto.KeyPress, xproto.KeyPress, xproto.KeyRelease, xproto.KeyRelease,
	} {
		event, err := x.conn.WaitForEvent()
		for err == nil {
			if _, mapping := event.(xproto.MappingNotifyEvent); !mapping {
				break
			}
			event, err = x.conn.WaitForEvent()
		}
		if err != nil || event == nil || event.Bytes()[0] != want {
			t.Fatalf("input event %T, %v, want X11 event opcode %d", event, err, want)
		}
	}
	value := "Dotway — thử nghiệm"
	for _, text := range []string{value, "replacement", ""} {
		if err := backend.WriteClipboard(ctx, text); err != nil {
			t.Fatal(err)
		}
		received, err := backend.ReadClipboard(ctx)
		if err != nil || received != text {
			t.Fatalf("clipboard = %q, %v, want %q", received, err, text)
		}
	}
	if err := backend.Type(ctx, "😀", 0); err == nil {
		t.Fatal("missing layout character was accepted")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := backend.Click(cancelled, image.Pt(25, 25), "left", false); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled click: %v", err)
	}
}

func TestX11PointerMoveAndWheel(t *testing.T) {
	xvfbFixture(t)
	ctx := t.Context()
	x, err := openX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	fixtureWindow(t, x)
	pointer := New().(PointerController)
	want := image.Pt(40, 50)
	if err := pointer.Move(ctx, want); err != nil {
		t.Fatal(err)
	}
	state, err := xproto.QueryPointer(x.conn, x.root).Reply()
	if err != nil || image.Pt(int(state.RootX), int(state.RootY)) != want {
		t.Fatalf("pointer did not move: %+v, %v", state, err)
	}
	if err := pointer.Scroll(ctx, want, 1, -1); err != nil {
		t.Fatal(err)
	}
	for _, detail := range []byte{5, 7} {
		event, err := x.conn.WaitForEvent()
		pressed, ok := event.(xproto.ButtonPressEvent)
		if err != nil || !ok || byte(pressed.Detail) != detail {
			t.Fatalf("wheel press: %+v, %v, want button %d", event, err, detail)
		}
		event, err = x.conn.WaitForEvent()
		released, ok := event.(xproto.ButtonReleaseEvent)
		if err != nil || !ok || byte(released.Detail) != detail {
			t.Fatalf("wheel release: %+v, %v, want button %d", event, err, detail)
		}
	}
}

func TestX11Stress(t *testing.T) {
	if os.Getenv("DOTWAY_TEST_X11_STRESS") != "1" {
		t.Skip("set DOTWAY_TEST_X11_STRESS=1 for 1000-cycle stress")
	}
	xvfbFixture(t)
	ctx := t.Context()
	fixture, err := openX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.close()
	fixtureWindow(t, fixture)
	_ = fixture.wire.SetDeadline(time.Time{})
	var drain sync.WaitGroup
	defer drain.Wait()
	defer fixture.wire.Close()
	drain.Go(func() {
		for {
			event, _ := fixture.conn.WaitForEvent()
			if event == nil {
				return
			}
		}
	})
	backend := New()
	fds := func() int {
		files, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		return len(files)
	}
	before := fds()
	duration := time.Now()
	region := image.Rect(21, 22, 341, 262)
	for i := range 1000 {
		im, err := backend.Capture(ctx, &region)
		if err != nil || im.Bounds().Size() != region.Size() {
			t.Fatalf("capture cycle %d: %v", i, err)
		}
		if err := backend.Click(ctx, image.Pt(25, 25), "left", false); err != nil {
			t.Fatalf("input cycle %d: %v", i, err)
		}
		if err := backend.Type(ctx, "A", 0); err != nil {
			t.Fatalf("keyboard cycle %d: %v", i, err)
		}
		if _, err := backend.ActiveWindow(ctx); err != nil {
			t.Fatalf("window cycle %d: %v", i, err)
		}
	}
	if after := fds(); after != before {
		t.Fatalf("file descriptors before=%d after=%d", before, after)
	}
	t.Logf("1000 cycles capture + click + type + active-window in %s, file descriptors=%d before/after", time.Since(duration), before)
}

// Two test-owned windows intentionally share title and geometry. The native
// identity must distinguish them without exposing a raw X11 window handle.
func TestX11WindowIdentity(t *testing.T) {
	xvfbFixture(t)
	ctx := t.Context()
	x, err := openX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	first := fixtureWindow(t, x)
	backend := New()
	a, err := backend.ActiveWindow(ctx)
	if err != nil || len(a.WindowID) != 32 {
		t.Fatalf("first identity: %+v %v", a, err)
	}
	second := fixtureWindow(t, x)
	b, err := backend.ActiveWindow(ctx)
	if err != nil || a.Title != b.Title || a.Bounds != b.Bounds || a.WindowID == b.WindowID || len(b.WindowID) != 32 {
		t.Fatalf("native identities are not distinct: %+v %+v %v", a, b, err)
	}
	if first == second {
		t.Fatal("test fixture reused its window")
	}
	if err := xproto.SetInputFocusChecked(x.conn, 1, first, 0).Check(); err != nil {
		t.Fatal(err)
	}
	again, err := backend.ActiveWindow(ctx)
	if err != nil || again.WindowID != a.WindowID {
		t.Fatalf("identity not stable: %+v %v", again, err)
	}
}

func TestX11WindowApplicationIdentity(t *testing.T) {
	xvfbFixture(t)
	ctx := t.Context()
	x, err := openX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	main, dialog := fixtureWindow(t, x), fixtureWindow(t, x)
	pidAtom, err := x.atom("_NET_WM_PID", false)
	if err != nil {
		t.Fatal(err)
	}
	setWord := func(window xproto.Window, atom, typ xproto.Atom, value uint32) {
		t.Helper()
		payload := make([]byte, 4)
		xgb.Put32(payload, value)
		if err := xproto.ChangePropertyChecked(x.conn, xproto.PropModeReplace, window, atom, typ, 32, 1, payload).Check(); err != nil {
			t.Fatal(err)
		}
	}
	setWord(dialog, xproto.AtomWmTransientFor, xproto.AtomWindow, uint32(main))
	setWord(dialog, pidAtom, xproto.AtomCardinal, uint32(os.Getpid()))
	desktop := New()
	owned, err := desktop.ActiveWindow(ctx)
	exe, exeErr := os.Readlink("/proc/self/exe")
	if err != nil || exeErr != nil || owned.PID != os.Getpid() || owned.ProcessName != filepath.Base(exe) ||
		owned.ScopeID != ScopeIdentity("x11", exe) || owned.RootOwnerID != x11WindowID(main) ||
		owned.WindowID != x11WindowID(dialog) || owned.Elevated || !owned.Controllable {
		t.Fatalf("verified scoped owner mismatch: %+v / %v", owned, err)
	}
	// Isolated scoped capture is provided by per-window composition and
	// masking; see scope_capture_linux_test.go.
	if _, ok := desktop.(ScopedDesktop); !ok {
		t.Fatal("X11 does not advertise isolated scoped capture")
	}
	identity, ok := desktop.(ScopeIdentityDesktop)
	if !ok {
		t.Fatal("X11 scope identity/hit-testing is not exposed")
	}
	hit, err := identity.WindowAt(ctx, image.Pt(30, 30))
	if err != nil || hit.WindowID != owned.WindowID || hit.ScopeID != owned.ScopeID || !hit.Controllable {
		t.Fatalf("X11 WindowAt()=%+v / %v, want %+v", hit, err, owned)
	}

	// A client-supplied PID cannot override the X server's resource ownership.
	setWord(dialog, pidAtom, xproto.AtomCardinal, uint32(os.Getpid()+1))
	unverified, err := desktop.ActiveWindow(ctx)
	if err != nil || unverified.PID != 0 || unverified.ScopeID != "" ||
		unverified.RootOwnerID != "" || unverified.WindowID != owned.WindowID || unverified.Controllable {
		t.Fatalf("unverified PID claim became controllable: %+v / %v", unverified, err)
	}

	// A matching dialog cannot inherit a transient link to an unverified owner.
	setWord(dialog, pidAtom, xproto.AtomCardinal, uint32(os.Getpid()))
	setWord(main, pidAtom, xproto.AtomCardinal, uint32(os.Getpid()+1))
	detached, err := desktop.ActiveWindow(ctx)
	if err != nil || detached.PID != os.Getpid() || detached.RootOwnerID != "" || detached.Controllable {
		t.Fatalf("unverified transient owner was accepted: %+v / %v", detached, err)
	}
	setWord(main, pidAtom, xproto.AtomCardinal, uint32(os.Getpid()))
	setWord(main, xproto.AtomWmTransientFor, xproto.AtomWindow, uint32(dialog))
	loop, err := desktop.ActiveWindow(ctx)
	if err != nil || loop.PID != os.Getpid() || loop.RootOwnerID != "" || loop.Controllable {
		t.Fatalf("cyclic transient owner was accepted: %+v / %v", loop, err)
	}
}

func TestX11ActivateUsesNetActiveWindow(t *testing.T) {
	xvfbFixture(t)
	ctx := t.Context()
	wm, err := openX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer wm.close()
	first := fixtureWindow(t, wm)
	second := fixtureWindow(t, wm)

	activeAtom, err := wm.atom("_NET_ACTIVE_WINDOW", false)
	if err != nil {
		t.Fatal(err)
	}
	setActive := func(window xproto.Window) {
		t.Helper()
		payload := make([]byte, 4)
		xgb.Put32(payload, uint32(window))
		if err := xproto.ChangePropertyChecked(wm.conn, xproto.PropModeReplace, wm.root, activeAtom,
			xproto.AtomWindow, 32, 1, payload).Check(); err != nil {
			t.Fatal(err)
		}
		if err := xproto.SetInputFocusChecked(wm.conn, xproto.InputFocusParent, window, xproto.TimeCurrentTime).Check(); err != nil {
			t.Fatal(err)
		}
	}
	setActive(second)

	mask := uint32(xproto.EventMaskSubstructureRedirect | xproto.EventMaskSubstructureNotify)
	if err := xproto.ChangeWindowAttributesChecked(wm.conn, wm.root, xproto.CwEventMask, []uint32{mask}).Check(); err != nil {
		t.Fatal(err)
	}
	want, err := wm.describeWindow(first)
	if err != nil || want.WindowID == "" || want.PID == 0 || want.ScopeID == "" {
		t.Fatalf("fixture identity: %+v / %v", want, err)
	}

	handled := make(chan error, 1)
	go func() {
		for {
			event, eventErr := wm.conn.WaitForEvent()
			if eventErr != nil {
				handled <- eventErr
				return
			}
			msg, ok := event.(xproto.ClientMessageEvent)
			if !ok || msg.Type != activeAtom {
				continue
			}
			if msg.Window != first || msg.Format != 32 || msg.Data.Data32[0] != 2 {
				handled <- fmt.Errorf("unexpected activation message: %+v", msg)
				return
			}
			payload := make([]byte, 4)
			xgb.Put32(payload, uint32(first))
			handleErr := xproto.ChangePropertyChecked(wm.conn, xproto.PropModeReplace, wm.root, activeAtom,
				xproto.AtomWindow, 32, 1, payload).Check()
			if handleErr == nil {
				handleErr = xproto.SetInputFocusChecked(wm.conn, xproto.InputFocusParent, first, xproto.TimeCurrentTime).Check()
			}
			handled <- handleErr
			return
		}
	}()

	ctl, ok := New().(AppController)
	if !ok {
		t.Fatal("X11 AppController is not exposed")
	}
	got, err := ctl.Activate(ctx, AppTarget{WindowID: want.WindowID})
	if err != nil || got.WindowID != want.WindowID || got.PID != want.PID || got.ScopeID != want.ScopeID {
		t.Fatalf("Activate()=%+v / %v, want %+v", got, err, want)
	}
	select {
	case err := <-handled:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("window manager did not receive _NET_ACTIVE_WINDOW")
	}
}

func TestX11AppTargetMatchingIsExact(t *testing.T) {
	w := Window{WindowID: "window", ScopeID: "scope", ProcessName: "libreoffice"}
	for _, tc := range []struct {
		target AppTarget
		want   bool
	}{
		{AppTarget{WindowID: "window"}, true},
		{AppTarget{WindowID: "other"}, false},
		{AppTarget{ScopeID: "scope"}, true},
		{AppTarget{ScopeID: "other"}, false},
		{AppTarget{App: "LibreOffice"}, true},
		{AppTarget{App: "libre"}, false},
	} {
		if got := x11AppTargetMatches(tc.target, w); got != tc.want {
			t.Fatalf("x11AppTargetMatches(%+v)=%v, want %v", tc.target, got, tc.want)
		}
	}
}

func TestLinuxDesktopRuntimeBindingIsExact(t *testing.T) {
	app := resolvedDesktopApp{
		Path:           "/opt/libreoffice/program/soffice",
		Identity:       ScopeIdentity("x11", "/opt/libreoffice/program/soffice"),
		StartupWMClass: "libreoffice-calc",
	}
	runtimePath := "/opt/libreoffice/program/soffice.bin"
	runtimeScope := ScopeIdentity("x11", runtimePath)
	for _, tc := range []struct {
		name, instance, class, path, scope string
		want                               bool
	}{
		{"class match", "libreoffice", "libreoffice-calc", runtimePath, runtimeScope, true},
		{"instance match", "LIBREOFFICE-CALC", "Soffice", runtimePath, runtimeScope, true},
		{"wrong class", "libreoffice", "Soffice", runtimePath, runtimeScope, false},
		{"different install dir", "libreoffice", "libreoffice-calc", "/opt/other/soffice.bin", ScopeIdentity("x11", "/opt/other/soffice.bin"), false},
		{"wrong runtime scope", "libreoffice", "libreoffice-calc", runtimePath, "other", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := linuxDesktopRuntimeMatches(app, tc.instance, tc.class, tc.path, tc.scope); got != tc.want {
				t.Fatalf("linuxDesktopRuntimeMatches()=%v, want %v", got, tc.want)
			}
		})
	}
	if _, _, ok := parseX11WMClass([]byte("libreoffice\x00libreoffice-calc\x00")); !ok {
		t.Fatal("valid WM_CLASS was rejected")
	}
	for _, raw := range [][]byte{nil, []byte("one"), []byte("a\x00b\x00c\x00")} {
		if _, _, ok := parseX11WMClass(raw); ok {
			t.Fatalf("invalid WM_CLASS accepted: %q", raw)
		}
	}
}

func TestXAuthorityAcceptsLocalGDMEmptyDisplay(t *testing.T) {
	host := "dotb-dev5"
	cookie := []byte("0123456789abcdef")
	writeAuthority := func(t *testing.T, family uint16, address, display string) string {
		t.Helper()
		var authority bytes.Buffer
		if err := binary.Write(&authority, binary.BigEndian, family); err != nil {
			t.Fatal(err)
		}
		for _, field := range [][]byte{[]byte(address), []byte(display), []byte("MIT-MAGIC-COOKIE-1"), cookie} {
			if err := binary.Write(&authority, binary.BigEndian, uint16(len(field))); err != nil {
				t.Fatal(err)
			}
			authority.Write(field)
		}
		path := filepath.Join(t.TempDir(), "Xauthority")
		if err := os.WriteFile(path, authority.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	got, err := xAuthority(writeAuthority(t, 256, host, ""), host, "0")
	if err != nil || got != "30313233343536373839616263646566" {
		t.Fatalf("GDM-style local authority rejected: %q / %v", got, err)
	}
	if _, err := xAuthority(writeAuthority(t, 256, "other-host", ""), host, "0"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("foreign host authority accepted: %v", err)
	}
	if _, err := xAuthority(writeAuthority(t, 65535, host, ""), host, "0"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("FamilyWild authority accepted unexpectedly: %v", err)
	}
}

func TestX11ActivateScopedBlocksBeforeEffect(t *testing.T) {
	xvfbFixture(t)
	ctx := t.Context()
	x, err := openX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	targetID := fixtureWindow(t, x)
	otherID := fixtureWindow(t, x)
	if err := xproto.SetInputFocusChecked(x.conn, xproto.InputFocusParent, otherID, xproto.TimeCurrentTime).Check(); err != nil {
		t.Fatal(err)
	}
	target, err := x.describeWindow(targetID)
	if err != nil || !target.Controllable || target.ScopeID == "" {
		t.Fatalf("target identity: %+v / %v", target, err)
	}
	before, err := x.activeWindowID()
	if err != nil || before != otherID {
		t.Fatalf("fixture focus before scoped activation=%d / %v", before, err)
	}
	ctl, ok := New().(ScopedApps)
	if !ok {
		t.Fatal("X11 ScopedApps is not exposed")
	}
	_, err = ctl.ActivateScoped(ctx, AppTarget{WindowID: target.WindowID}, func(w Window) error {
		if !SameSemanticWindow(target, w) {
			t.Fatalf("authorization saw changed target: got %+v want %+v", w, target)
		}
		return ErrScopeDenied
	})
	if !errors.Is(err, ErrScopeDenied) || errors.Is(err, ErrActivationEffect) {
		t.Fatalf("scope refusal crossed activation boundary: %v", err)
	}
	after, err := x.activeWindowID()
	if err != nil || after != before {
		t.Fatalf("focus changed despite pre-effect refusal: before=%d after=%d err=%v", before, after, err)
	}
}
