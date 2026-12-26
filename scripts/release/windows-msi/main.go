// Bind the exact Linux-built desktop payload using a native Windows WiX worker.
package main

import (
	"archive/zip"
	"crypto/sha256"
	"debug/pe"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

//go:embed Dotway.wxs Dotway.wxl
var recipe embed.FS

var semver = regexp.MustCompile("^(0|[1-9][0-9]{0,2})[.](0|[1-9][0-9]{0,2})[.](0|[1-9][0-9]{0,2})(?:-rc[.]([1-9][0-9]{0,2}))?$")

func productVersion(v string) (string, error) {
	m := semver.FindStringSubmatch(v)
	if m == nil {
		return "", errors.New("unsupported MSI release version")
	}
	a, _ := strconv.Atoi(m[1])
	b, _ := strconv.Atoi(m[2])
	patch, _ := strconv.Atoi(m[3])
	rc := 255
	if m[4] != "" {
		rc, _ = strconv.Atoi(m[4])
		if rc >= 255 {
			return "", errors.New("MSI rc must be 1..254")
		}
	}
	if a > 255 || b > 255 || patch > 255 {
		return "", errors.New("MSI version component exceeds 255")
	}
	return fmt.Sprintf("%d.%d.%d", a, b, 256*patch+rc), nil
}

type file struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
	SHA   string `json:"sha256"`
}

func sum(path string) (file, error) {
	f, err := os.Open(path)
	if err != nil {
		return file{}, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return file{filepath.Base(path), n, hex.EncodeToString(h.Sum(nil))}, err
}
func unpack(path, dir, version, revision, channel string) error {
	z, err := zip.OpenReader(path)
	if err != nil {
		return err
	}
	defer z.Close()
	// Match the full archive before writing. Destinations come only from this
	// fixed list, never from ZIP names, even when compiling on Windows.
	names := [...]string{"dotway.exe", "dotway-agent.exe", "THIRD_PARTY_NOTICES.txt", "CORE_THIRD_PARTY_NOTICES.txt", "payload.json"}
	if len(z.File) != len(names) {
		return errors.New("unexpected payload member count")
	}
	members := make(map[string]*zip.File, len(names))
	for _, entry := range z.File {
		if members[entry.Name] != nil || !entry.Mode().IsRegular() || entry.UncompressedSize64 > 100<<20 || entry.UncompressedSize64 == 0 {
			return errors.New("invalid or duplicate payload member")
		}
		members[entry.Name] = entry
	}
	for _, name := range names {
		if members[name] == nil {
			return errors.New("missing payload files")
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, name := range names {
		entry := members[name]
		in, err := entry.Open()
		if err != nil {
			return err
		}
		out, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			in.Close()
			return err
		}
		n, err := io.Copy(out, io.LimitReader(in, int64(entry.UncompressedSize64)+1))
		if errors.Join(err, in.Close(), out.Close()) != nil || n != int64(entry.UncompressedSize64) {
			return errors.New("corrupt payload")
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "payload.json"))
	if err != nil {
		return err
	}
	var p struct {
		Schema                     int
		Version, Revision, Channel string
		Files                      []file
	}
	if json.Unmarshal(data, &p) != nil || p.Schema != 2 || p.Version != version || p.Revision != revision || p.Channel != channel || len(p.Files) != 4 {
		return errors.New("payload identity mismatch")
	}
	required := map[string]bool{"dotway.exe": true, "dotway-agent.exe": true, "THIRD_PARTY_NOTICES.txt": true, "CORE_THIRD_PARTY_NOTICES.txt": true}
	for _, f := range p.Files {
		if !required[f.Name] {
			return errors.New("invalid payload index")
		}
		delete(required, f.Name)
		path := filepath.Join(dir, f.Name)
		if got, e := sum(path); e != nil || got != f {
			return fmt.Errorf("hash mismatch for %s", f.Name)
		}
		if strings.HasSuffix(f.Name, ".exe") {
			exe, e := pe.Open(path)
			if e != nil {
				return e
			}
			machine := exe.Machine
			exe.Close()
			if machine != pe.IMAGE_FILE_MACHINE_AMD64 {
				return errors.New("expected Windows x64 binaries")
			}
		}
	}
	return os.WriteFile(filepath.Join(dir, "VERSION"), []byte(version+"\n"), 0600)
}

func assemble(input, version, revision, wix, extension, out string) error {
	numeric, err := productVersion(version)
	if err != nil {
		return err
	}
	if !regexp.MustCompile("^[0-9a-f]{40}$").MatchString(revision) {
		return errors.New("invalid source revision")
	}
	channel := "stable"
	if strings.Contains(version, "-rc.") {
		channel = "rc"
	}
	data, err := os.ReadFile(input)
	if err != nil {
		return err
	}
	var meta struct {
		Schema                              int
		Product, Version, Revision, Channel string
		Payloads                            []file
		Artifacts                           []json.RawMessage
	}
	if json.Unmarshal(data, &meta) != nil || meta.Product != "dotway" || meta.Schema != 2 || meta.Version != version || meta.Revision != revision || meta.Channel != channel || len(meta.Payloads) != 1 {
		return errors.New("unexpected PC manifest")
	}
	stem := "dotway-" + version + "-windows-amd64"
	zipPath := filepath.Join(filepath.Dir(input), stem+"-payload.zip")
	if got, e := sum(zipPath); e != nil || got != meta.Payloads[0] {
		return errors.New("wrong payload hash or size")
	}
	target := filepath.Join(out, stem+".msi")
	for _, p := range []string{target, filepath.Join(out, "desktop-pc.json")} {
		if _, err = os.Lstat(p); !os.IsNotExist(err) {
			return errors.New("output already exists or is inaccessible")
		}
	}
	dir, err := os.MkdirTemp(out, ".bind-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err = unpack(zipPath, dir, version, revision, channel); err != nil {
		return err
	}
	for _, name := range []string{"Dotway.wxs", "Dotway.wxl"} {
		b, e := recipe.ReadFile(name)
		if e != nil {
			return e
		}
		if err = os.WriteFile(filepath.Join(dir, name), b, 0600); err != nil {
			return err
		}
	}
	if !filepath.IsAbs(wix) || !filepath.IsAbs(extension) {
		return errors.New("WiX and UI extension DLL paths must be absolute")
	}
	cmd := exec.Command("dotnet", "--roll-forward", "Major", wix, "build", "-arch", "x64", "-ext", extension, "-d", "MsiVersion="+numeric, "-d", "Version="+version, "-loc", "Dotway.wxl", "Dotway.wxs", "-out", filepath.Base(target))
	cmd.Dir = dir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err = cmd.Run(); err != nil {
		return err
	}
	bound := filepath.Join(dir, filepath.Base(target))
	f, err := sum(bound)
	if err != nil {
		return err
	}
	artifact, err := json.Marshal(map[string]any{"name": f.Name, "bytes": f.Bytes, "sha256": f.SHA, "platform": "windows", "arch": "amd64", "type": "msi", "signing": "unsigned-" + channel, "acceptance": "manual-native-acceptance-pending", "msi_version": numeric})
	if err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err = json.Unmarshal(data, &raw); err != nil {
		return err
	}
	delete(raw, "payloads")
	raw["artifacts"], err = json.Marshal(append(meta.Artifacts, artifact))
	if err != nil {
		return err
	}
	final, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(dir, "desktop-pc.json"), append(final, '\n'), 0600); err != nil {
		return err
	}
	if err = os.Rename(bound, target); err != nil {
		return err
	}
	if err = os.Rename(filepath.Join(dir, "desktop-pc.json"), filepath.Join(out, "desktop-pc.json")); err != nil {
		return err
	}
	fmt.Println(f.SHA, f.Name, numeric)
	return nil
}
func main() {
	input := flag.String("manifest", "", "path to PC build manifest")
	version := flag.String("version", "", "exact product version")
	revision := flag.String("revision", "", "exact source revision")
	wix := flag.String("wix", "", "absolute wix.dll path")
	ext := flag.String("ui", "", "absolute WixToolset.UI.wixext.dll path")
	out := flag.String("out", "", "existing output directory")
	flag.Parse()
	if err := assemble(*input, *version, *revision, *wix, *ext, *out); err != nil {
		log.Fatal(err)
	}
}
