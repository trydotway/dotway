//go:build !windows && !linux

package desktopruntime

import "os"

func workerFramePipe() (*os.File, *os.File, error) { return os.Pipe() }
