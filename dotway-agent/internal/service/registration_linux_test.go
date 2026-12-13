//go:build linux

package service

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestRegisteredSystemdProfileRoundTrip(t *testing.T) {
	cfg := Config{BinaryPath: `/opt/Dotway "QA"/dotway-agent`, StateDir: "/home/test/Profile 50%/uat-agent", ServerURL: "https://mcp-uat.example.test"}
	got, err := parseSystemdRegistration(string(renderSystemd(cfg)))
	if err != nil || !reflect.DeepEqual(got, cfg) {
		t.Fatalf("registered profile = %#v, %v; want %#v", got, err, cfg)
	}
}

func TestRegisteredSystemdProfileRejectsAmbiguityAndExpansion(t *testing.T) {
	cfg := Config{BinaryPath: "/usr/lib/dotway/dotway-agent", StateDir: "/home/test/uat-agent", ServerURL: "https://mcp-uat.example.test"}
	unit := string(renderSystemd(cfg))
	for name, source := range map[string]string{
		"no-service":        strings.Replace(unit, "[Service]", "[Ignored]", 1),
		"duplicate-service": unit + "\n[Service]\n",
		"duplicate-start":   strings.Replace(unit, "Type=simple", "Type=simple\nExecStart=", 1),
		"shell":             strings.Replace(unit, `"service-run"`, `"sh"`, 1),
		"relative-state":    strings.Replace(unit, `"/home/test/uat-agent"`, `"relative"`, 1),
		"environment":       strings.Replace(unit, `"/home/test/uat-agent"`, `"$STATE"`, 1),
		"specifier":         strings.Replace(unit, `"/home/test/uat-agent"`, `"%h/uat-agent"`, 1),
		"unquoted":          strings.Replace(unit, `"--server"`, `--server`, 1),
		"userinfo":          strings.Replace(unit, "https://mcp-uat.example.test", "https://user:secret@example.test", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseSystemdRegistration(source); err == nil {
				t.Fatal("ambiguous profile was accepted")
			}
		})
	}
}

func TestRegisteredSystemdProfileRequiresMatchingLoadedUnit(t *testing.T) {
	path := "/home/test/.config/systemd/user/dotway-agent.service"
	valid := "FragmentPath=" + path + "\nDropInPaths=\nNeedDaemonReload=no\n"
	if err := validateSystemdRegistrationSource(path, valid); err != nil {
		t.Fatal(err)
	}
	for name, properties := range map[string]string{
		"different-fragment": strings.Replace(valid, path, "/etc/systemd/user/dotway-agent.service", 1),
		"drop-in":            strings.Replace(valid, "DropInPaths=", "DropInPaths=/home/test/override.conf", 1),
		"reload":             strings.Replace(valid, "NeedDaemonReload=no", "NeedDaemonReload=yes", 1),
		"missing-properties": "FragmentPath=" + path + "\n",
		"duplicate-property": valid + "FragmentPath=" + path + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			if err := validateSystemdRegistrationSource(path, properties); err == nil {
				t.Fatal("ambiguous effective profile was accepted")
			}
		})
	}
}

func TestRegistrationFileIsBoundedAndReadOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "registration")
	original := []byte("registration fixture")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := readRegistrationFile(path)
	if err != nil || string(got) != string(original) {
		t.Fatalf("read = %q, %v", got, err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := readRegistrationFile(link); err == nil {
		t.Fatal("symlink accepted")
	}
	if err := os.WriteFile(filepath.Join(dir, "large"), make([]byte, 32769), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readRegistrationFile(filepath.Join(dir, "large")); err == nil {
		t.Fatal("oversize registration accepted")
	}
	if _, err := readRegistrationFile(filepath.Join(dir, "missing")); !os.IsNotExist(err) {
		t.Fatalf("missing registration: %v", err)
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != string(original) {
		t.Fatal("read changed registration")
	}
}
