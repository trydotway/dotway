package tools

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dotway.dev/agent/internal/policy"
)

func BenchmarkEditBlock(b *testing.B) {
	for _, fixture := range []struct {
		name string
		size int
	}{{"4KiB", 4 << 10}, {"4MiB", 4 << 20}} {
		b.Run(fixture.name, func(b *testing.B) {
			dir := b.TempDir()
			path := filepath.Join(dir, "edit.txt")
			manager, err := policy.Global()
			if err != nil {
				b.Fatal(err)
			}
			prior := manager.Config().AllowedDirectories
			b.Cleanup(func() {
				if err := manager.Set("allowedDirectories", prior); err != nil {
					b.Error(err)
				}
			})
			if err := manager.Set("allowedDirectories", []string{dir}); err != nil {
				b.Fatal(err)
			}
			old, next := "original-marker", "new-edit-marker"
			padding := strings.Repeat("x", (fixture.size-len(old))/2)
			if err := os.WriteFile(path, []byte(padding+old+padding), 0o600); err != nil {
				b.Fatal(err)
			}
			args := map[string]any{"file_path": path}
			b.ReportAllocs()
			for b.Loop() {
				args["old_string"], args["new_string"] = old, next
				if _, err := editBlock(b.Context(), args); err != nil {
					b.Fatal(err)
				}
				old, next = next, old
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, []byte(padding+old+padding)) {
				b.Fatalf("edited fixture differs from expected bytes: %v", err)
			}
		})
	}
}
