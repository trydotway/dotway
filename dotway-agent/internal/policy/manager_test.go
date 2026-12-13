package policy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func testManager(t *testing.T) *Manager {
	t.Helper()
	dir := t.TempDir()
	m, err := Open(filepath.Join(dir, "config.json"), filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	return m
}
func TestDefaultBlockedCommandsAndOptionalOverride(t *testing.T) {
	m := testManager(t)
	if err := m.CheckCommand("sudo true"); err == nil {
		t.Fatal("default sudo deny missing")
	}
	if err := m.Set("blockedCommands", []string{"forbidden"}); err != nil {
		t.Fatal(err)
	}
	denied := []string{
		"forbidden", "true && forbidden", "true || forbidden", "echo ok | forbidden", "true; forbidden", "(forbidden)",
		"'forbidden'", "for'bi'dden", `for\bidden`, "echo $(forbidden)", "echo \x60forbidden\x60",
		"bash -c 'forbidden'", "env X=1 forbidden", "command forbidden", "exec forbidden",
		`x=forbidden; "$x"`, "pwsh -EncodedCommand AAA", "cmd /c forbidden", "eval forbidden", "source file.sh", "env $UNKNOWN", "forb*dden", "alias f=forbidden",
	}
	for _, command := range denied {
		if m.CheckCommand(command) == nil {
			t.Errorf("allowed %q", command)
		}
	}
	allowed := []string{"printf '%s' forbidden", "echo 'forbidden; still data'", "git status && go test ./...", "python3 -i", "python3 -c 'print(1)'", "bash --noprofile --norc"}
	for _, command := range allowed {
		if err := m.CheckCommand(command); err != nil {
			t.Errorf("%q: %v", command, err)
		}
	}
	if m.CheckCommandForShell("Write-Output ok; forbidden", "powershell.exe") == nil {
		t.Fatal("unsupported dialect accepted")
	}
}
func TestPathConfinement(t *testing.T) {
	m := testManager(t)
	dir := t.TempDir()
	allowed := filepath.Join(dir, "allowed")
	outside := filepath.Join(dir, "outside")
	for _, p := range []string{allowed, outside} {
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Set("allowedDirectories", []string{allowed}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{allowed, filepath.Join(allowed, "new", "nested.txt")} {
		if err := m.CheckPath(p); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{outside, filepath.Join(allowed, "..", "outside", "secret"), allowed + "-sibling", string([]byte{'a', 0, 'b'})} {
		if m.CheckPath(p) == nil {
			t.Fatalf("allowed %q", p)
		}
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(outside, filepath.Join(allowed, "escape")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(outside, "missing"), filepath.Join(allowed, "dangling")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("loop", filepath.Join(allowed, "loop")); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"escape/file", "dangling", "loop"} {
			if m.CheckPath(filepath.Join(allowed, name)) == nil {
				t.Fatal("symlink accepted", name)
			}
		}
		r, _, err := m.OpenPath(filepath.Join(allowed, "new.txt"))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if err := r.Symlink(outside, "racing-link"); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Open("racing-link/secret"); err == nil {
			t.Fatal("Root escaped confinement")
		}
	}
}
func TestAuditRedactionAndRotation(t *testing.T) {
	m := testManager(t)
	m.Audit("tool.call", "allowed", map[string]any{"password": "SENSITIVE_PASSWORD", "nested": map[string]any{"authorization": "SENSITIVE_AUTH"}, "input": "token=SENSITIVE_TOKEN Bearer SENSITIVE_BEARER", "large": strings.Repeat("x", 100000)})
	raw, err := os.ReadFile(m.auditPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"SENSITIVE_PASSWORD", "SENSITIVE_AUTH", "SENSITIVE_TOKEN", "SENSITIVE_BEARER"} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("secret leaked", secret)
		}
	}
	var rec map[string]any
	if err = json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	if rec["event"] != "tool.call" || rec["outcome"] != "allowed" {
		t.Fatal(rec)
	}
	for i := 0; i < 5; i++ {
		if err = os.WriteFile(m.auditPath, []byte(strings.Repeat("x", auditMaxBytes)), 0o600); err != nil {
			t.Fatal(err)
		}
		m.Audit("rotate", "denied", nil)
	}
	for i := 1; i <= auditBackups; i++ {
		if _, err = os.Stat(m.auditPath + "." + string(rune('0'+i))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = os.Stat(m.auditPath + ".4"); !os.IsNotExist(err) {
		t.Fatal("unbounded rotation")
	}
}
func TestChildEnvironment(t *testing.T) {
	got := ChildEnv([]string{"PATH=/bin", "DOTB_GATEWAY_TOKEN=secret", "DOTWAY_ENROLLMENT_SECRET=secret", "CF_API_TOKEN=secret", "AWS_ACCESS_KEY_ID=secret", "DOTB_ENROLLMENT_CODE=secret", "LANG=en_US.UTF-8"})
	if strings.Contains(strings.Join(got, "\n"), "secret") {
		t.Fatal(got)
	}
	if len(got) != 2 {
		t.Fatal(got)
	}
}

func TestOversizedAuditAtStartup(t *testing.T) {
	m := testManager(t)
	if err := os.WriteFile(m.auditPath, []byte(strings.Repeat("x", auditMaxBytes)), 0o600); err != nil {
		t.Fatal(err)
	}
	m.Audit("startup", "allowed", nil)
	st, err := os.Stat(m.auditPath)
	if err != nil || st.Size() > auditMaxBytes {
		t.Fatal("startup exceeded rotation bound", err)
	}
	if _, err = os.Stat(m.auditPath + ".1"); err != nil {
		t.Fatal("startup did not rotate", err)
	}
}

func TestDefaultShellWithUnsupportedLoginShell(t *testing.T) {
	t.Setenv("SHELL", "/bin/zsh")
	m := testManager(t)
	want := "/bin/bash"
	if runtime.GOOS == "windows" {
		want = "powershell.exe"
	}
	if got := m.Config().DefaultShell; got != want {
		t.Fatalf("default shell = %q, want %q", got, want)
	}
	if err := m.Set("defaultShell", "/bin/zsh"); err != nil {
		t.Fatal(err)
	}
	if got := m.Config().DefaultShell; got != "/bin/zsh" {
		t.Fatalf("explicit shell changed to %q", got)
	}
	if err := m.CheckCommandForShell("printf fixture", m.Config().DefaultShell); err == nil ||
		!strings.Contains(err.Error(), "unsupported in restricted mode") {
		t.Fatalf("configured zsh must fail closed: %v", err)
	}
	if err := m.CheckCommand("zsh -f -i"); err == nil ||
		!strings.Contains(err.Error(), "unsupported nested shell") {
		t.Fatalf("nested zsh must fail closed: %v", err)
	}
}

func TestUnrestrictedPolicyKeepsLoginShellDefault(t *testing.T) {
	t.Setenv("SHELL", "/bin/zsh")
	cfg := Config{}
	normalize(&cfg)
	want := "/bin/zsh"
	if runtime.GOOS == "windows" {
		want = "powershell.exe"
	}
	if cfg.DefaultShell != want {
		t.Fatalf("unrestricted default shell = %q, want %q", cfg.DefaultShell, want)
	}
}
