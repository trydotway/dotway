//go:build windows

package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// This is an opt-in native boundary probe, not a GUI interaction test. A new
// inactive desktop never receives input, windows, screenshots or switch rights.
func TestWindowsInactiveDesktopGuard(t *testing.T) {
	if os.Getenv("DOTWAY_NATIVE_DETACHED_TEST") != "1" {
		t.Skip("inactive-desktop probe requires an explicit lease, identity and binary hash")
	}
	_, digest, err := nativeFixturePreflight(t.Context(), "consented")
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := probeWindowsInactiveDesktop(t.Context()); err != nil {
		t.Fatal(err)
	}
	evidence(t, "inactive_desktop_boundary", map[string]any{
		"sha256": digest, "lease": os.Getenv("DOTWAY_NATIVE_LEASE"),
		"guard_refused": true, "input_desktop_unchanged": true,
		"thread_restored": true, "desktop_closed": true,
		"input_sent": false, "image_captured": false, "gui_opened": false,
		"duration_us": time.Since(started).Microseconds(),
	})
}

func probeWindowsInactiveDesktop(ctx context.Context) (result error) {
	runtime.LockOSThread()
	var isolated uintptr
	attached := false
	tid, _, _ := threadID.Call()
	original, _, callErr := getThreadDesktop.Call(tid)
	if original == 0 {
		runtime.UnlockOSThread()
		return winError("GetThreadDesktop", callErr)
	}
	defer func() {
		// If restoration fails, leave this goroutine locked so the runtime
		// retires its OS thread when the failed test exits.
		if attached {
			ok, _, err := user32.NewProc("SetThreadDesktop").Call(original)
			if ok == 0 {
				result = errors.Join(result, winError("restore fixture thread desktop", err))
				return
			}
			current, _, _ := getThreadDesktop.Call(tid)
			if current != original {
				result = errors.Join(result, errors.New("fixture thread desktop restoration was not verified"))
				return
			}
		}
		if isolated != 0 {
			if ok, _, err := closeDesktop.Call(isolated); ok == 0 {
				result = errors.Join(result, winError("CloseDesktop fixture", err))
			}
		}
		runtime.UnlockOSThread()
	}()
	if desktopName(original) != "Default" {
		return errors.New("inactive-desktop probe requires the original Default desktop")
	}
	inputName := func() (string, error) {
		handle, _, err := openInputDesktop.Call(0, 0, 1)
		if handle == 0 {
			return "", winError("OpenInputDesktop fixture", err)
		}
		defer closeDesktop.Call(handle)
		name := desktopName(handle)
		if name == "" {
			return "", errors.New("cannot verify input desktop name")
		}
		return name, nil
	}
	before, err := inputName()
	if err != nil || before != "Default" {
		return errors.Join(errors.New("inactive-desktop probe requires the original input desktop"), err)
	}
	name := fmt.Sprintf("DotwayInactiveQA_%d_%d", os.Getpid(), time.Now().UnixNano())
	wideName, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	// READOBJECTS | CREATEWINDOW | WRITEOBJECTS. Intentionally no SWITCHDESKTOP.
	isolated, _, callErr = user32.NewProc("CreateDesktopW").Call(
		uintptr(unsafe.Pointer(wideName)), 0, 0, 0, 0x0083, 0)
	if isolated == 0 {
		return winError("CreateDesktopW fixture", callErr)
	}
	if ok, _, err := user32.NewProc("SetThreadDesktop").Call(isolated); ok == 0 {
		return winError("SetThreadDesktop fixture", err)
	}
	attached = true
	current, _, _ := getThreadDesktop.Call(tid)
	if desktopName(current) != name {
		return errors.New("fixture is not attached to its own inactive desktop")
	}
	// Probe the session guard only: no input or screen-reading method is
	// called even if a future guard regression incorrectly permits access.
	if err := (winDesktop{}).CheckCaptureSession(ctx); !errors.Is(err, ErrUnavailable) {
		return fmt.Errorf("inactive desktop guard returned %v, want ErrUnavailable", err)
	}
	after, err := inputName()
	if err != nil {
		return err
	}
	if before != after {
		return errors.New("input desktop changed during inactive-desktop probe")
	}
	return nil
}

// Pre-cancelled calls must return before opening any desktop or sending input.
func TestWindowsNativePreCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	backend := winDesktop{}
	calls := map[string]func() error{
		"capture_session": func() error { return backend.CheckCaptureSession(ctx) },
		"capture":         func() error { _, err := backend.Capture(ctx, nil); return err },
		"active_window":   func() error { _, err := backend.ActiveWindow(ctx); return err },
		"displays":        func() error { _, err := backend.Displays(ctx); return err },
		"click":           func() error { return backend.Click(ctx, image.Pt(0, 0), "left", false) },
		"type":            func() error { return backend.Type(ctx, "synthetic", 0) },
		"draw":            func() error { return backend.Draw(ctx, []image.Point{{0, 0}, {1, 1}}) },
		"clipboard_read":  func() error { _, err := backend.ReadClipboard(ctx); return err },
		"clipboard_write": func() error { return backend.WriteClipboard(ctx, "synthetic") },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			if err := call(); !errors.Is(err, context.Canceled) {
				t.Fatalf("pre-cancelled native call returned %v, want context.Canceled", err)
			}
		})
	}
}
