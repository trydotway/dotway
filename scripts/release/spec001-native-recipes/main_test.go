package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGenerateRecipesDeterministicAndBounded(t *testing.T) {
	const version = "0.2.0-qa.20261203.5"
	const revision = "0123456789abcdef0123456789abcdef01234567"
	root1 := t.TempDir()
	root2 := t.TempDir()
	a, err := generate(version, revision, root1)
	if err != nil {
		t.Fatal(err)
	}
	b, err := generate(version, revision, root2)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"windows-msi.md", "linux-rpm.spec", "macos-dmg.sh", "android-apk.md", "manifest.json"} {
		left, err := os.ReadFile(filepath.Join(a, name))
		if err != nil {
			t.Fatal(err)
		}
		right, err := os.ReadFile(filepath.Join(b, name))
		if err != nil {
			t.Fatal(err)
		}
		if string(left) != string(right) {
			t.Fatalf("%s is not deterministic", name)
		}
		if strings.Contains(strings.ToLower(string(left)), "password=") || strings.Contains(string(left), "/home/") {
			t.Fatalf("%s contains host-specific or secret-like content", name)
		}
	}
	raw, err := os.ReadFile(filepath.Join(a, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m recipeManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Files) != 4 || m.Status["android_apk"] == "" {
		t.Fatalf("unexpected manifest: %+v", m)
	}
}

func TestGenerateRecipesRejectsUnsafeInputs(t *testing.T) {
	out := t.TempDir()
	for _, tc := range []struct{ version, revision string }{
		{"", strings.Repeat("a", 40)},
		{"1.0", strings.Repeat("a", 40)},
		{"1.0.0", "ABC"},
	} {
		if _, err := generate(tc.version, tc.revision, out); err == nil {
			t.Fatalf("accepted version=%q revision=%q", tc.version, tc.revision)
		}
	}
}
