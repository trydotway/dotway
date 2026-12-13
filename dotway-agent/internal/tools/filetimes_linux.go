//go:build linux

package tools

import (
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// fileTimes returns the birth time from statx when the filesystem records
// it (otherwise the status-change time, as libuv does) and the access time.
// The handle is opened with O_PATH: it never blocks on a FIFO and does not
// read or modify the file.
func fileTimes(root *os.Root, rel string, st os.FileInfo) (created, accessed time.Time) {
	created, accessed = st.ModTime(), st.ModTime()
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		created, accessed = time.Unix(s.Ctim.Unix()), time.Unix(s.Atim.Unix())
	}
	if root == nil {
		return created, accessed
	}
	f, err := root.OpenFile(rel, unix.O_PATH, 0)
	if err != nil {
		return created, accessed
	}
	defer f.Close()
	var stx unix.Statx_t
	if unix.Statx(int(f.Fd()), "", unix.AT_EMPTY_PATH, unix.STATX_BTIME|unix.STATX_ATIME, &stx) != nil {
		return created, accessed
	}
	if stx.Mask&unix.STATX_BTIME != 0 {
		created = time.Unix(stx.Btime.Sec, int64(stx.Btime.Nsec))
	}
	if stx.Mask&unix.STATX_ATIME != 0 {
		accessed = time.Unix(stx.Atime.Sec, int64(stx.Atime.Nsec))
	}
	return created, accessed
}
