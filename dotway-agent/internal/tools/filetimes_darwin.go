//go:build darwin

package tools

import (
	"os"
	"syscall"
	"time"
)

// fileTimes returns the birth and last-access times from stat.
func fileTimes(_ *os.Root, _ string, st os.FileInfo) (created, accessed time.Time) {
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		return time.Unix(s.Birthtimespec.Unix()), time.Unix(s.Atimespec.Unix())
	}
	return st.ModTime(), st.ModTime()
}
