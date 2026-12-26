package desktopruntime

import (
	"os"

	"golang.org/x/sys/windows"
)

func workerFramePipe() (*os.File, *os.File, error) {
	var r, w windows.Handle
	if err := windows.CreatePipe(&r, &w, nil, workerPipeBuffer); err != nil {
		return nil, nil, os.NewSyscallError("CreatePipe", err)
	}
	return os.NewFile(uintptr(r), "capture-worker-out"), os.NewFile(uintptr(w), "capture-worker-in"), nil
}
