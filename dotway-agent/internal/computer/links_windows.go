package computer

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var assocQueryString = windows.NewLazySystemDLL("shlwapi.dll").NewProc("AssocQueryStringW")

// linkHandlerPath asks the shell which executable opens a scheme for this user.
func linkHandlerPath(scheme string) (string, error) {
	const assocStrExecutable = 2
	name, err := windows.UTF16PtrFromString(scheme)
	if err != nil {
		return "", err
	}
	verb, _ := windows.UTF16PtrFromString("open")
	var path [windows.MAX_LONG_PATH]uint16
	size := uint32(len(path))
	r, _, _ := assocQueryString.Call(0, assocStrExecutable, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(&path[0])), uintptr(unsafe.Pointer(&size)))
	if r != 0 {
		return "", fmt.Errorf("%w: no default browser is set", ErrAppNotFound)
	}
	browser := windows.UTF16ToString(path[:])
	if !filepath.IsAbs(browser) || !strings.EqualFold(filepath.Ext(browser), ".exe") {
		return "", ErrAppUnverifiable
	}
	return browser, nil
}

// OpenLink hands the link to the shell's own handler with ShellExecute. That
// takes the link as data; cmd.exe is not involved.
func (winDesktop) OpenLink(ctx context.Context, link string, allow func(string) bool) (string, error) {
	link, err := NormalizeLink(link)
	if err != nil {
		return "", err
	}
	end, err := beginWindows(ctx)
	if err != nil {
		return "", err
	}
	defer end()
	scheme, _, _ := strings.Cut(link, ":")
	browser, err := linkHandlerPath(scheme)
	if err != nil {
		return "", err
	}
	id := windowsScopeID(browser)
	if allow != nil && !allow(id) {
		return "", ErrScopeDenied
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	verb, _ := windows.UTF16PtrFromString("open")
	target, err := windows.UTF16PtrFromString(link)
	if err != nil {
		return "", err
	}
	if r, _, _ := shellExecute.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(target)), 0, 0, 1); r <= 32 {
		return "", errors.New("the default browser could not be opened")
	}
	return id, nil
}
