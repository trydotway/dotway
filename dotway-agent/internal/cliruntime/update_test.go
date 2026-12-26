package cliruntime

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// npmFixture serves one version of the package whose program is this test
// binary, which answers "version" (see TestMain).
func npmFixture(t *testing.T, change func(dist map[string]string, archive []byte) []byte) string {
	t.Helper()
	program, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	var packed bytes.Buffer
	plain, _ := gzip.NewWriterLevel(&packed, gzip.BestSpeed)
	files := tar.NewWriter(plain)
	for name, content := range map[string][]byte{
		"package/bin/" + commandName():    program,
		"package/LICENSE":                 []byte("license"),
		"package/../../../escaped":        []byte("no"),
		"package/package.json":            []byte("{}"),
		"package/THIRD_PARTY_NOTICES.txt": []byte("notices"),
	} {
		_ = files.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(content))})
		_, _ = files.Write(content)
	}
	_ = files.Close()
	_ = plain.Close()
	archive := packed.Bytes()
	sum := sha512.Sum512(archive)

	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	file := "/@trydotway/" + packageName() + "/-/" + packageName() + "-" + testVersion + ".tgz"
	dist := map[string]string{"tarball": server.URL + file, "integrity": "sha512-" + base64.StdEncoding.EncodeToString(sum[:])}
	if change != nil {
		archive = change(dist, archive)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/@trydotway%2f" + packageName() + "/" + testVersion:
			_ = json.NewEncoder(w).Encode(map[string]any{"dist": dist})
		case file:
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	})
	return server.URL
}

func TestUpdateCommandReplacesTheProgram(t *testing.T) {
	store := Store{Home: filepath.Join(t.TempDir(), "home with space")}
	target := filepath.Join(store.commandDir(), commandName())
	if err := os.MkdirAll(store.commandDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("former"), 0o755); err != nil {
		t.Fatal(err)
	}
	registry := npmFixture(t, nil)
	update, err := store.UpdateCommand(t.Context(), registry, testVersion)
	if err != nil || update.Program != target {
		t.Fatalf("%+v %v", update, err)
	}
	if err = selfCheck(t.Context(), target, testVersion); err != nil {
		t.Fatal(err)
	}
	// The new version does not work here after all: back to the former one.
	if err = update.Restore(); err != nil {
		t.Fatal(err)
	}
	if content, _ := os.ReadFile(target); string(content) != "former" {
		t.Fatal("the former program did not come back")
	}
	if update, err = store.UpdateCommand(t.Context(), registry, testVersion); err != nil {
		t.Fatal(err)
	}
	update.Keep()
	entries, _ := os.ReadDir(store.commandDir())
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".update-") || strings.HasPrefix(entry.Name(), "dotway.old-") || entry.Name() == "escaped" || entry.Name() == "package.json" {
			t.Errorf("left behind: %s", entry.Name())
		}
	}
	if notices, _ := os.ReadFile(filepath.Join(store.commandDir(), "THIRD_PARTY_NOTICES.txt")); string(notices) != "notices" {
		t.Error("notices are missing")
	}
}

func TestUpdateCommandKeepsTheOldProgramOnEveryFailure(t *testing.T) {
	for name, tc := range map[string]struct {
		mode   string
		change func(map[string]string, []byte) []byte
	}{
		"damaged": {change: func(_ map[string]string, archive []byte) []byte {
			archive[len(archive)/2] ^= 1
			return archive
		}},
		"other address": {change: func(dist map[string]string, archive []byte) []byte {
			dist["tarball"] = "https://example.test/dotway.tgz"
			return archive
		}},
		"weak checksum": {change: func(dist map[string]string, archive []byte) []byte {
			dist["integrity"] = "sha1-AAAA"
			return archive
		}},
		"does not start": {mode: "broken"},
		"other version":  {mode: "other"},
	} {
		t.Run(name, func(t *testing.T) {
			store := Store{Home: t.TempDir()}
			target := filepath.Join(store.commandDir(), commandName())
			_ = os.MkdirAll(store.commandDir(), 0o755)
			_ = os.WriteFile(target, []byte("former"), 0o755)
			registry := npmFixture(t, tc.change)
			t.Setenv("CLIRUNTIME_TEST_MODE", tc.mode)
			if _, err := store.UpdateCommand(t.Context(), registry, testVersion); err == nil {
				t.Fatal("accepted")
			}
			if content, _ := os.ReadFile(target); string(content) != "former" {
				t.Fatal("the working program was replaced")
			}
			if entries, _ := os.ReadDir(store.commandDir()); len(entries) != 1 {
				t.Fatalf("left behind: %v", entries)
			}
		})
	}
}

func TestCommandIsOnlyTheInstalledProgram(t *testing.T) {
	if got := (Store{Home: t.TempDir()}).Command(); got != "" {
		t.Fatalf("another program updates itself: %q", got)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	if err = os.Symlink(filepath.Dir(self), filepath.Join(home, "cli")); err != nil {
		t.Skip(err)
	}
	if got := (Store{Home: home}).Command(); got != filepath.Join(home, "cli", commandName()) {
		t.Fatalf("got %q", got)
	}
}
