package tools

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// get_file_info reports the real access and creation times, not the
// modification time three times (connector stability: exact outcome versus
// the Desktop Commander 1.4.1 baseline, which reports birthtime and atime).
func TestGetFileInfoReportsDistinctTimes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fixture-times.txt")
	if err := os.WriteFile(path, []byte("Source=synthetic\nMarker=TIMES\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	accessed := time.Date(2001, 2, 3, 4, 5, 6, 789_000_000, time.UTC)
	modified := time.Date(2002, 3, 4, 5, 6, 7, 123_000_000, time.UTC)
	if err := os.Chtimes(path, accessed, modified); err != nil {
		t.Fatal(err)
	}
	result, err := getFileInfo(context.Background(), map[string]any{"path": path})
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]string{}
	for _, line := range strings.Split(fileInfoText(result), "\n") {
		key, value, ok := strings.Cut(line, ": ")
		if ok {
			fields[key] = strings.Trim(value, `"`)
		}
	}
	if fields["modified"] != "2002-03-04T05:06:07.123Z" {
		t.Fatalf("modified = %q", fields["modified"])
	}
	if fields["accessed"] != "2001-02-03T04:05:06.789Z" {
		t.Fatalf("accessed = %q (must be the access time, not the modification time)", fields["accessed"])
	}
	created, err := time.Parse("2006-01-02T15:04:05.000Z", fields["created"])
	if err != nil {
		t.Fatalf("created %q is not a millisecond ISO timestamp: %v", fields["created"], err)
	}
	// APFS may clamp birthtime when a test forces mtime to a date earlier than
	// the original creation time. Other CI filesystems used here retain the
	// independent birthtime and should continue proving that distinction.
	if runtime.GOOS != "darwin" && created.Year() < 2020 {
		t.Fatalf("created = %q reflects a forced timestamp, not the creation time", fields["created"])
	}
	if fields["size"] != "30" || fields["lineCount"] != "2" || fields["isFile"] != "true" {
		t.Fatalf("other fields changed: %v", fields)
	}
}

func fileInfoText(result any) string {
	obj, _ := result.(map[string]any)
	items, _ := obj["content"].([]any)
	var b strings.Builder
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			text, _ := m["text"].(string)
			b.WriteString(text)
		}
	}
	return b.String()
}
