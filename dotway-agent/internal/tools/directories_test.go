package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListDirectoryDoesNotSilentlyTruncateNormalLargeTopLevel(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 2105; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("item-%04d.txt", i)), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	result, err := listDirectory(context.Background(), map[string]any{"path": dir, "depth": 1})
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Count(extractText(result), "[FILE]")
	if got != 2105 {
		t.Fatalf("list_directory returned %d/2105 files", got)
	}
}
