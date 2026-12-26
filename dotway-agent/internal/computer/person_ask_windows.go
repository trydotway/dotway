package computer

import (
	"context"
	"errors"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	messageBox        = user32.NewProc("MessageBoxW")
	enumThreadWindows = user32.NewProc("EnumThreadWindows")
)

var _ PersonAsker = winDesktop{}

type askedWindow struct{ hwnd uintptr }

var askedCallback = windows.NewCallback(func(hwnd uintptr, found *askedWindow) uintptr {
	if windowsClassName(hwnd) == "#32770" {
		found.hwnd = hwnd
		return 0
	}
	return 1
})

func (winDesktop) AskPerson(ctx context.Context, title, text string) (bool, error) {
	const (
		// Yes and No, a question mark, No is the default, above other windows.
		// It does not ask for the front, or the next "y" of a person who types
		// in another program would be an answer.
		flags     = 0x4 | 0x20 | 0x100 | 0x40000
		answerYes = 6
		answerNo  = 7
		// No one reads a question this fast.
		tooFast = 800 * time.Millisecond
	)
	caption, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return false, err
	}
	question, err := windows.UTF16PtrFromString(text)
	if err != nil {
		return false, err
	}
	thread, answer := make(chan uint32, 1), make(chan uintptr, 1)
	failed := make(chan error, 1)
	asked := time.Now()
	go func() {
		end, err := beginWindows(ctx)
		if err != nil {
			failed <- err
			return
		}
		defer end()
		release, _ := keepFront()
		time.AfterFunc(time.Second, release)
		thread <- windows.GetCurrentThreadId()
		result, _, _ := messageBox.Call(0, uintptr(unsafe.Pointer(question)), uintptr(unsafe.Pointer(caption)), flags)
		answer <- result
	}()
	var tid uint32
	select {
	case err := <-failed:
		return false, err
	case tid = <-thread:
	}
	go raiseQuestion(tid)
	select {
	case result := <-answer:
		if result == 0 {
			return false, ErrUnavailable
		}
		if time.Since(asked) < tooFast {
			return false, errors.New("the question was closed before anybody could read it")
		}
		return result == answerYes, nil
	case <-ctx.Done():
	}
	for range 20 {
		if hwnd := questionOf(tid); hwnd != 0 {
			goldenPostMessage.Call(hwnd, 0x0111, answerNo, 0) // WM_COMMAND
		}
		select {
		case <-answer:
			return false, ErrNoAnswer
		case <-time.After(50 * time.Millisecond):
		}
	}
	return false, ErrNoAnswer
}

// questionOf is the handle of the question that thread tid shows, or 0.
func questionOf(tid uint32) uintptr {
	found := new(askedWindow)
	enumThreadWindows.Call(uintptr(tid), askedCallback, uintptr(unsafe.Pointer(found)))
	return found.hwnd
}

// raiseQuestion puts the question above the other windows. Windows shows it
// behind the one in front, because it does not ask for the front itself, and
// does so a moment after the window exists. So it takes more than one attempt.
func raiseQuestion(tid uint32) {
	const noSizeNoMove = 0x1 | 0x2
	for raised := 0; raised < 5; {
		time.Sleep(200 * time.Millisecond)
		hwnd := questionOf(tid)
		if hwnd == 0 {
			if raised > 0 {
				return // answered
			}
			continue
		}
		if visible, _, _ := isWindowVisible.Call(hwnd); visible == 0 {
			continue
		}
		goldenSetWindowPos.Call(hwnd, goldenHWND_TOPMOST, 0, 0, 0, 0, noSizeNoMove|goldenSWP_NOACTIVATE)
		raised++
	}
}
