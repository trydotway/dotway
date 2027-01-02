//go:build windows

package computer

import (
	"golang.org/x/sys/windows"
	"unsafe"
)

// Restrict confirmation to OS-originated hardware input. SendMessage and
// SendInput cannot select a choice. Local Stop remains unconditional.
var getPromptInputSource = windows.NewLazySystemDLL("user32.dll").NewProc("GetCurrentInputMessageSource")

func nativePromptHardwareInput() bool {
	var source struct{ Device, Origin uint32 }
	if getPromptInputSource.Find() != nil {
		return false
	}
	ok, _, _ := getPromptInputSource.Call(uintptr(unsafe.Pointer(&source)))
	return ok != 0 && source.Origin == 1 // IMO_HARDWARE
}
