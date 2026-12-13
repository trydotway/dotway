package computer

import (
	"context"
	"errors"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	openClipboardW    = user32.NewProc("OpenClipboard")
	closeClipboardW   = user32.NewProc("CloseClipboard")
	emptyClipboardW   = user32.NewProc("EmptyClipboard")
	dataAvailableW    = user32.NewProc("IsClipboardFormatAvailable")
	getClipboardDataW = user32.NewProc("GetClipboardData")
	setClipboardDataW = user32.NewProc("SetClipboardData")
	createWindowW     = user32.NewProc("CreateWindowExW")
	destroyWindow     = user32.NewProc("DestroyWindow")
	globalAlloc       = kernel.NewProc("GlobalAlloc")
	globalFree        = kernel.NewProc("GlobalFree")
	globalLock        = kernel.NewProc("GlobalLock")
	globalUnlock      = kernel.NewProc("GlobalUnlock")
	globalSize        = kernel.NewProc("GlobalSize")
)

const clipboardUnicode = 13

func winOpenClipboard(ctx context.Context, hwnd uintptr) error {
	var lastErr error
	for range 5 {
		ok, _, err := openClipboardW.Call(hwnd)
		if ok != 0 {
			return nil
		}
		lastErr = err
		if err := wait(ctx, 20*time.Millisecond); err != nil {
			return err
		}
	}
	return winError("OpenClipboard", lastErr)
}

func (winDesktop) ReadClipboard(ctx context.Context) (string, error) {
	end, err := beginWindows(ctx)
	if err != nil {
		return "", err
	}
	defer end()
	if err := winOpenClipboard(ctx, 0); err != nil {
		return "", err
	}
	defer closeClipboardW.Call()
	ok, _, _ := dataAvailableW.Call(clipboardUnicode)
	if ok == 0 {
		return "", nil
	}
	handle, _, err := getClipboardDataW.Call(clipboardUnicode)
	if handle == 0 {
		return "", winError("GetClipboardData", err)
	}
	size, _, err := globalSize.Call(handle)
	if size < 2 {
		return "", winError("GlobalSize", err)
	}
	ptr, _, err := globalLock.Call(handle)
	if ptr == 0 {
		return "", winError("GlobalLock", err)
	}
	defer globalUnlock.Call(handle)
	data := unsafe.Slice(unsafeClipboardPointer(ptr), int(min(size/2, MaxClipboardBytes+1)))
	for i, v := range data {
		if v == 0 {
			text := string(utf16.Decode(data[:i]))
			if len(text) <= MaxClipboardBytes {
				return text, nil
			}
			break
		}
	}
	return "", errors.New("clipboard text exceeds the limit or has no terminator")
}

// GlobalLock returns a pointer to OS-managed memory that is held until
// GlobalUnlock. The address is returned by the system call as an integer.
func unsafeClipboardPointer(address uintptr) *uint16 {
	return *(**uint16)(unsafe.Pointer(&address))
}

func (winDesktop) WriteClipboard(ctx context.Context, text string) error {
	if len(text) > MaxClipboardBytes {
		return errors.New("clipboard text exceeds the limit")
	}
	data, err := windows.UTF16FromString(text)
	if err != nil {
		return errors.New("clipboard text may not contain a NUL")
	}
	end, err := beginWindows(ctx)
	if err != nil {
		return err
	}
	defer end()
	staticClass := [...]uint16{'S', 'T', 'A', 'T', 'I', 'C', 0}
	window, _, err := createWindowW.Call(0, uintptr(unsafe.Pointer(&staticClass[0])), 0, 0,
		0, 0, 0, 0, ^uintptr(2), 0, 0, 0) // HWND_MESSAGE
	if window == 0 {
		return winError("CreateWindowExW", err)
	}
	defer destroyWindow.Call(window)
	handle, _, err := globalAlloc.Call(2, uintptr(len(data)*2)) // GMEM_MOVEABLE
	if handle == 0 {
		return winError("GlobalAlloc", err)
	}
	defer func() {
		if handle != 0 {
			globalFree.Call(handle)
		}
	}()
	ptr, _, err := globalLock.Call(handle)
	if ptr == 0 {
		return winError("GlobalLock", err)
	}
	copy(unsafe.Slice(unsafeClipboardPointer(ptr), len(data)), data)
	globalUnlock.Call(handle)
	if err := winOpenClipboard(ctx, window); err != nil {
		return err
	}
	defer closeClipboardW.Call()
	if err := checkInitialInput(ctx, nil); err != nil {
		return err
	}
	ok, _, err := emptyClipboardW.Call()
	if ok == 0 {
		return winError("EmptyClipboard", err)
	}
	ok, _, err = setClipboardDataW.Call(clipboardUnicode, handle)
	if ok == 0 {
		return winError("SetClipboardData", err)
	}
	handle = 0 // Windows owns the allocation after successful SetClipboardData.
	return nil
}
