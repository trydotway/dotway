//go:build windows

package tools

import (
	ptylib "github.com/aymanbagabas/go-pty"
	"io"
)

func newPTYStream(pt ptylib.Pty) (io.ReadWriteCloser, error) { return pt, nil }
