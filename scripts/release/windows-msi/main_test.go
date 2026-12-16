package main

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMSIVersion(t *testing.T) {
	for v, want := range map[string]string{"2.0.0-rc.7": "2.0.7", "2.0.0-rc.8": "2.0.8", "2.0.0-rc.254": "2.0.254", "2.0.0": "2.0.255", "2.0.1-rc.1": "2.0.257", "255.255.255": "255.255.65535"} {
		if got, e := productVersion(v); e != nil || got != want {
			t.Fatalf("%s produced %s, error %v", v, got, e)
		}
	}
	for _, v := range []string{"2.0.0-rc.0", "2.0.0-rc.255", "2.0.0-rc.08", "2.0.0-beta", "02.1.0", "256.0.0", "0.256.1", "0.0.256", "2.0.0/.."} {
		if _, e := productVersion(v); e == nil {
			t.Fatalf("accepted %s", v)
		}
	}
}
func TestUnpackRejectsUntrustedFiles(t *testing.T) {
	for _, entries := range [][]string{{"../outside"}, {"dotway.exe", "dotway.exe"}, {"dotway-agent.exe"}, {"payload.json", "unapproved.dll"}} {
		root := t.TempDir()
		path := filepath.Join(root, "test.zip")
		f, e := os.Create(path)
		if e != nil {
			t.Fatal(e)
		}
		w := zip.NewWriter(f)
		for _, name := range entries {
			part, err := w.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			part.Write([]byte("test"))
		}
		if e = w.Close(); e != nil {
			t.Fatal(e)
		}
		f.Close()
		dir := filepath.Join(root, "extract")
		os.Mkdir(dir, 0700)
		if unpack(path, dir, "2.0.0", strings.Repeat("a", 40), "stable") == nil {
			t.Fatal("invalid archive accepted")
		}
		if _, e = os.Stat(filepath.Join(root, "outside")); !os.IsNotExist(e) {
			t.Fatal("extracted outside the work directory")
		}
	}
}
func TestUntrustedManifest(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "input.json")
	sha := strings.Repeat("a", 40)
	if err := os.WriteFile(path, []byte("{\"schema\":2,\"product\":\"dotway\",\"version\":\"2.0.0\",\"revision\":\""+sha+"\",\"channel\":\"stable\",\"payloads\":[{}]}"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, rev := range []string{sha, strings.Repeat("b", 40)} {
		e := assemble(path, "2.0.0", rev, "", "", root)
		if e == nil || !strings.Contains(e.Error(), map[bool]string{true: "wrong payload", false: "unexpected PC manifest"}[sha == rev]) {
			t.Fatalf("unexpected error %v", e)
		}
	}
}
