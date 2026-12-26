package computer

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	displayOff = 0
	displayOn  = 1

	displayWakeLimit = 4 * time.Second
	// Programs notice the light a moment later and then paint again.
	displayRepaint = 900 * time.Millisecond
)

var (
	powrprof             = windows.NewLazySystemDLL("powrprof.dll")
	powerSettingRegister = powrprof.NewProc("PowerSettingRegisterNotification")
	setExecutionState    = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetThreadExecutionState")

	consoleDisplayState = windows.GUID{Data1: 0x6fe69556, Data2: 0x704a, Data3: 0x47a0, Data4: [8]byte{0x8f, 0x24, 0xc2, 0x8d, 0x93, 0x6f, 0xda, 0x47}}
)

// displayPower holds what Windows last said about the light of the display.
var displayPower struct {
	subscription powerSubscription
	once         sync.Once
	first        chan struct{}
	state        atomic.Int32 // -1 until Windows said something
	err          error
}

type powerSubscription struct{ callback, context uintptr }

// powerSetting is POWERBROADCAST_SETTING with a number as its data.
type powerSetting struct {
	setting windows.GUID
	length  uint32
	value   uint32
}

var displayPowerChanged = windows.NewCallback(func(_ uintptr, kind uintptr, s *powerSetting) uintptr {
	const powerSettingChange = 0x8013
	if kind == powerSettingChange && s != nil && s.setting == consoleDisplayState && s.length >= 4 {
		if displayPower.state.Swap(int32(s.value)) < 0 {
			close(displayPower.first)
		}
	}
	return 0
})

// watchDisplay registers once for the life of the process. Windows answers at
// once with the current state.
func watchDisplay() error {
	displayPower.once.Do(func() {
		displayPower.first = make(chan struct{})
		displayPower.state.Store(-1)
		if displayPower.err = powerSettingRegister.Find(); displayPower.err != nil {
			return
		}
		displayPower.subscription.callback = displayPowerChanged
		var handle uintptr
		const notifyCallback = 2
		if status, _, _ := powerSettingRegister.Call(uintptr(unsafe.Pointer(&consoleDisplayState)), notifyCallback,
			uintptr(unsafe.Pointer(&displayPower.subscription)), uintptr(unsafe.Pointer(&handle))); status != 0 {
			displayPower.err = fmt.Errorf("PowerSettingRegisterNotification: %w", windows.Errno(status))
			return
		}
		select {
		case <-displayPower.first:
		case <-time.After(300 * time.Millisecond):
		}
	})
	return displayPower.err
}

func (winDesktop) KeepDisplayOn(ctx context.Context) (bool, error) {
	// ES_SYSTEM_REQUIRED and ES_DISPLAY_REQUIRED without ES_CONTINUOUS: both
	// idle timers start again, and nothing has to be given back later.
	setExecutionState.Call(3)
	if watchDisplay() != nil {
		return false, nil // nobody can tell, so nothing is claimed
	}
	if state := displayPower.state.Load(); state == displayOn || state < 0 {
		return false, nil
	}
	dark := displayPower.state.Load() == displayOff
	end, err := beginWindows(ctx)
	if err != nil {
		return false, err
	}
	// Only input lights a display that is off. The pointer ends where it was.
	for _, dx := range []int32{1, -1} {
		move := winInput{union: mouseInput{x: dx, flags: 1}}
		sendInput.Call(1, uintptr(unsafe.Pointer(&move)), unsafe.Sizeof(move))
	}
	end()
	for until := time.Now().Add(displayWakeLimit); displayPower.state.Load() != displayOn; {
		if time.Now().After(until) {
			return false, fmt.Errorf("%w: the display is asleep and could not be woken", ErrUnavailable)
		}
		if err := wait(ctx, 20*time.Millisecond); err != nil {
			return false, err
		}
	}
	if !dark {
		return false, nil // only dimmed, programs kept painting
	}
	return true, wait(ctx, displayRepaint)
}
