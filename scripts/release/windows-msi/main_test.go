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
	for _, last := range []string{"../outside", `..\outside`, "dir/../payload.json", "./payload.json", "/payload.json", `C:\payload.json`, "payload.json:stream", "PAYLOAD.JSON", "dotway.exe", "unapproved.dll", "", "symlink"} {
		entries := []string{"dotway.exe", "dotway-agent.exe", "THIRD_PARTY_NOTICES.txt", "CORE_THIRD_PARTY_NOTICES.txt"}
		if last != "" {
			entries = append(entries, last)
		}
		root := t.TempDir()
		path := filepath.Join(root, "test.zip")
		f, e := os.Create(path)
		if e != nil {
			t.Fatal(e)
		}
		w := zip.NewWriter(f)
		for _, name := range entries {
			hdr := &zip.FileHeader{Name: name}
			if name == "symlink" {
				hdr.Name = "payload.json"
				hdr.SetMode(os.ModeSymlink | 0777)
			}
			part, err := w.CreateHeader(hdr)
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
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if unpack(path, dir, "2.0.0", strings.Repeat("a", 40), "stable") == nil {
			t.Fatalf("invalid archive accepted for %q", last)
		}
		if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
			t.Fatalf("invalid member %q must fail before extraction: %v %v", last, files, err)
		}
		if _, e = os.Stat(filepath.Join(root, "outside")); !os.IsNotExist(e) {
			t.Fatal("extracted outside the work directory")
		}
	}
}
func TestVerifierSelectsMSIFromAllEditionManifest(t *testing.T) {
	data, err := os.ReadFile("verify.ps1")
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, "$_.platform -eq 'windows' -and $_.type -eq 'msi'") {
		t.Fatal("verifier must ignore Windows headless archives and select only the MSI")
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
