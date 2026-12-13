//go:build !windows && !darwin && !linux

package tools

import (
	"os"
	"time"
)

func fileTimes(_ *os.Root, _ string, st os.FileInfo) (created, accessed time.Time) {
	return st.ModTime(), st.ModTime()
}
