//go:build linux

package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A symlink reports its target's access time, consistent with the other
// fields, which also describe the target.
func TestGetFileInfoSymlinkUsesTargetTimes(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.txt")
	if err := os.WriteFile(target, []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	accessed := time.Date(2003, 4, 5, 6, 7, 8, 456_000_000, time.UTC)
	if err := os.Chtimes(target, accessed, time.Date(2004, 5, 6, 7, 8, 9, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.txt")
	if err := os.Symlink("target.txt", link); err != nil {
		t.Fatal(err)
	}
	result, err := getFileInfo(context.Background(), map[string]any{"path": link})
	if err != nil {
		t.Fatal(err)
	}
	text := fileInfoText(result)
	if !strings.Contains(text, `accessed: "2003-04-05T06:07:08.456Z"`) || !strings.Contains(text, `modified: "2004-05-06T07:08:09.000Z"`) {
		t.Fatalf("symlink times do not describe the target:\n%s", text)
	}
}
