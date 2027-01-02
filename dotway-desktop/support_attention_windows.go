//go:build windows

package main

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var supportUser32 = syscall.NewLazyDLL("user32.dll")
var supportKernel32 = syscall.NewLazyDLL("kernel32.dll")
var supportEnumWindows = supportUser32.NewProc("EnumWindows")
var supportGetText = supportUser32.NewProc("GetWindowTextW")
var supportVisible = supportUser32.NewProc("IsWindowVisible")
var supportPID = supportUser32.NewProc("GetWindowThreadProcessId")
var supportForeground = supportUser32.NewProc("GetForegroundWindow")
var supportFlash = supportUser32.NewProc("FlashWindowEx")
var supportOpenProcess = supportKernel32.NewProc("OpenProcess")
var supportQueryImage = supportKernel32.NewProc("QueryFullProcessImageNameW")
var supportCloseHandle = supportKernel32.NewProc("CloseHandle")

type supportFlashInfo struct {
	Size    uint32
	Hwnd    uintptr
	Flags   uint32
	Count   uint32
	Timeout uint32
}

func supportBrowserWindow(h uintptr) bool {
	var pid uint32
	supportPID.Call(h, uintptr(unsafe.Pointer(&pid)))
	if pid == 0 {
		return false
	}
	p, _, _ := supportOpenProcess.Call(0x1000, 0, uintptr(pid))
	if p == 0 {
		return false
	}
	defer supportCloseHandle.Call(p)
	var b [1024]uint16
	n := uint32(len(b))
	r, _, _ := supportQueryImage.Call(p, 0, uintptr(unsafe.Pointer(&b[0])), uintptr(unsafe.Pointer(&n)))
	if r == 0 {
		return false
	}
	switch strings.ToLower(filepath.Base(syscall.UTF16ToString(b[:n]))) {
	case "msedge.exe", "chrome.exe", "firefox.exe", "brave.exe":
		return true
	}
	return false
}

// EnumWindows is synchronous; a single callback avoids unbounded Win32 callback allocation.
var supportScanMu sync.Mutex
var supportScanMarker string
var supportScanFound []uintptr
var supportScanCallback = syscall.NewCallback(func(h, _ uintptr) uintptr {
	v, _, _ := supportVisible.Call(h)
	if v == 0 || supportScanMarker == "" {
		return 1
	}
	var b [1024]uint16
	n, _, _ := supportGetText.Call(h, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)))
	if n != 0 && strings.Contains(syscall.UTF16ToString(b[:]), supportScanMarker) && supportBrowserWindow(h) {
		supportScanFound = append(supportScanFound, h)
	}
	return 1
})

func watchSupportAttention(ctx context.Context, nonce string) {
	// Unique marker bound to the Help click. Do not log or persist window titles.
	if len(nonce) != 32 {
		return
	}
	marker := "[DOTWAY-SUPPORT-" + nonce + "]"
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	var flashed bool
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			supportScanMu.Lock()
			supportScanMarker = marker
			supportScanFound = nil
			supportEnumWindows.Call(supportScanCallback, 0)
			found := append([]uintptr(nil), supportScanFound...)
			supportScanMarker = ""
			supportScanFound = nil
			supportScanMu.Unlock()
			if len(found) != 1 {
				flashed = false
				continue
			}
			if flashed {
				continue
			}
			foreground, _, _ := supportForeground.Call()
			if foreground == found[0] {
				continue
			}
			info := supportFlashInfo{Hwnd: found[0], Flags: 2, Count: 3, Timeout: 500}
			info.Size = uint32(unsafe.Sizeof(info))
			supportFlash.Call(uintptr(unsafe.Pointer(&info)))
			flashed = true
		}
	}
}
