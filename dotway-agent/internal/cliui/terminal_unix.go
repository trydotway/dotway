//go:build unix

package cliui

import (
	"os"

	"golang.org/x/sys/unix"
)

const nativeTrueColor = false

func terminalSize(f *os.File) (int, bool) {
	if f == nil {
		return 0, false
	}
	size, err := unix.IoctlGetWinsize(int(f.Fd()), unix.TIOCGWINSZ)
	if err != nil {
		return 0, false
	}
	return int(size.Col), true
}

func isTerminalInput(*os.File) bool { return false }

func enableANSI(*os.File) bool { return true }
