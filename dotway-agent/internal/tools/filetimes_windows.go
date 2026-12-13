//go:build windows

package tools

import (
	"os"
	"syscall"
	"time"
)

// fileTimes returns the creation and last-access times recorded by NTFS.
func fileTimes(_ *os.Root, _ string, st os.FileInfo) (created, accessed time.Time) {
	if data, ok := st.Sys().(*syscall.Win32FileAttributeData); ok {
		return time.Unix(0, data.CreationTime.Nanoseconds()), time.Unix(0, data.LastAccessTime.Nanoseconds())
	}
	return st.ModTime(), st.ModTime()
}
