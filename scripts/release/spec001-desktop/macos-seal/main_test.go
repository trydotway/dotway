package main

import (
	"bytes"
	"crypto/sha256"
	"debug/macho"
	"encoding/base64"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func fixture(t *testing.T, arch string) string {
	t.Helper()
	dir := t.TempDir()
	source := filepath.Join(dir, "main.go")
	if err := os.WriteFile(source, []byte("package main\nfunc main() { println(\"dotway\") }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(dir, "Fixture.app")
	helper := filepath.Join(app, "Contents", "Helpers", "Fixture Agent.app")
	for bundle, name := range map[string]string{app: "fixture", helper: "fixture-agent"} {
		for _, sub := range []string{"MacOS", "Resources"} {
			if err := os.MkdirAll(filepath.Join(bundle, "Contents", sub), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		plist := `<plist version="1.0"><dict><key>CFBundleIdentifier</key><string>test.dotway.` + name + `</string><key>CFBundleExecutable</key><string>` + name + `</string></dict></plist>`
		if err := os.WriteFile(filepath.Join(bundle, "Contents", "Info.plist"), []byte(plist), 0o400); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bundle, "Contents", "Resources", "a & b.txt"), []byte(name), 0o400); err != nil {
			t.Fatal(err)
		}
		build := exec.Command("go", "build", "-o", filepath.Join(bundle, "Contents", "MacOS", name), source)
		build.Env = append(os.Environ(), "GOOS=darwin", "GOARCH="+arch, "CGO_ENABLED=0", "GO111MODULE=off")
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	return app
}

// check reads the signature again, from the program alone.
func check(t *testing.T, bundle, program, identifier string) string {
	t.Helper()
	contents := filepath.Join(bundle, "Contents")
	path := filepath.Join(contents, "MacOS", program)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	file, err := macho.NewFile(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	var signature []byte
	offset := 0
	for _, load := range file.Loads {
		if b := load.Raw(); file.ByteOrder.Uint32(b) == codeSignature {
			if signature != nil {
				t.Fatal("two signatures")
			}
			offset = int(file.ByteOrder.Uint32(b[8:]))
			signature = raw[offset : offset+int(file.ByteOrder.Uint32(b[12:]))]
		}
	}
	if signature == nil || offset+len(signature) != len(raw) {
		t.Fatal("signature is not the end of the program")
	}
	edit := file.Segment("__LINKEDIT")
	if int(edit.Offset+edit.Filesz) != len(raw) || edit.Memsz < edit.Filesz {
		t.Fatalf("__LINKEDIT %+v of %d", edit.SegmentHeader, len(raw))
	}
	if be.Uint32(signature) != superBlobMagic || be.Uint32(signature[8:]) != 3 {
		t.Fatal("no signature")
	}
	blobs := map[uint32][]byte{}
	for i := range 3 {
		at := be.Uint32(signature[16+8*i:])
		blobs[be.Uint32(signature[12+8*i:])] = signature[at : at+be.Uint32(signature[at+4:])]
	}
	cd := blobs[0]
	if be.Uint32(cd[12:]) != 2 {
		t.Fatalf("flags %#x: only ad-hoc is honest here", be.Uint32(cd[12:]))
	}
	name := cd[be.Uint32(cd[20:]):]
	if name = name[:bytes.IndexByte(name, 0)]; string(name) != identifier {
		t.Fatalf("identifier %q", name)
	}
	hashes := int(be.Uint32(cd[16:]))
	slot := func(i int) string { return hex.EncodeToString(cd[hashes+32*i : hashes+32*i+32]) }
	sum := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	info, _ := os.ReadFile(filepath.Join(contents, "Info.plist"))
	resources, _ := os.ReadFile(filepath.Join(contents, "_CodeSignature", "CodeResources"))
	if slot(-1) != sum(info) || slot(-2) != sum(blobs[2]) || slot(-3) != sum(resources) {
		t.Fatal("Info.plist, requirements or resources are not bound")
	}
	pages := int(be.Uint32(cd[28:]))
	for i := range pages {
		if slot(i) != sum(raw[4096*i:min(4096*(i+1), offset)]) {
			t.Fatalf("page %d", i)
		}
	}
	if pages != (offset+4095)/4096 {
		t.Fatal("pages missing")
	}
	return sum(cd)[:40]
}

func TestSealBundle(t *testing.T) {
	for _, arch := range []string{"arm64", "amd64"} { // with and without a signature of the linker
		t.Run(arch, func(t *testing.T) {
			app := fixture(t, arch)
			for range 2 { // sealing again gives the same bytes
				hash, err := sealBundle(app)
				if err != nil {
					t.Fatal(err)
				}
				own := check(t, app, "fixture", "test.dotway.fixture")
				agent := check(t, filepath.Join(app, "Contents", "Helpers", "Fixture Agent.app"), "fixture-agent", "test.dotway.fixture-agent")
				if hex.EncodeToString(hash) != own {
					t.Fatalf("%x %s", hash, own)
				}
				listed, err := os.ReadFile(filepath.Join(app, "Contents", "_CodeSignature", "CodeResources"))
				if err != nil {
					t.Fatal(err)
				}
				raw, _ := hex.DecodeString(agent)
				content := sha256.Sum256([]byte("fixture"))
				for _, want := range []string{"<key>Helpers/Fixture Agent.app</key>", base64.StdEncoding.EncodeToString(raw), `cdhash H"` + agent + `"`,
					"<key>Resources/a &amp; b.txt</key>", base64.StdEncoding.EncodeToString(content[:])} {
					if !strings.Contains(string(listed), want) {
						t.Errorf("not sealed: %s", want)
					}
				}
			}
		})
	}
}

func TestSealRefusesWhatItCannotCover(t *testing.T) {
	app := fixture(t, "arm64")
	if err := os.WriteFile(filepath.Join(app, "Contents", "MacOS", "other"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := sealBundle(app); err == nil || !strings.Contains(err.Error(), "unexpected bundle entry") {
		t.Fatal(err)
	}
	if _, err := parseProgram([]byte("#!/bin/sh\n")); err == nil {
		t.Fatal("a script is no program")
	}
}
