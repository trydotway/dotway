//go:build linux

package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestSystemdUnitIsNativeBrandedAndRestartable(t *testing.T) {
	config := Config{
		BinaryPath: "/opt/dotway/bin/dotway-agent",
		StateDir:   "/home/test/.config/dotway/agent",
		ServerURL:  "https://mcp.dotway.example",
	}
	if err := config.Validate(); err != nil {
		t.Fatal(err)
	}
	unit := string(renderSystemd(config))
	for _, required := range []string{
		"Description=Dotway Agent",
		"ExecStart=\"/opt/dotway/bin/dotway-agent\" \"service-run\"",
		"Restart=on-failure",
		"RestartPreventExitStatus=78",
		"StartLimitIntervalSec=60",
		"StartLimitBurst=5",
	} {
		if !strings.Contains(unit, required) {
			t.Fatalf("unit missing %q: %s", required, unit)
		}
	}
	for _, legacy := range []string{"DOTB MCP", "dotb-mcp-agent", "node ", "npm ", "electron"} {
		if strings.Contains(strings.ToLower(unit), strings.ToLower(legacy)) {
			t.Fatalf("legacy/runtime dependency leaked into service unit: %q", legacy)
		}
	}
}

func TestServiceConfigRejectsRelativePaths(t *testing.T) {
	if err := (Config{BinaryPath: "dotway-agent", StateDir: "state", ServerURL: "https://example.test"}).Validate(); err == nil {
		t.Fatal("relative service paths accepted")
	}
}

func TestRunManagedCancelsOnLinuxServiceSignals(t *testing.T) {
	var cancel context.CancelFunc
	var gotSignals []os.Signal
	stopCalled := false
	notify := func(parent context.Context, signals ...os.Signal) (context.Context, context.CancelFunc) {
		gotSignals = append(gotSignals, signals...)
		ctx, cancelContext := context.WithCancel(parent)
		cancel = cancelContext
		return ctx, func() {
			stopCalled = true
			cancelContext()
		}
	}
	err := runManagedWithNotify("", func(ctx context.Context) error {
		cancel()
		<-ctx.Done()
		return ctx.Err()
	}, notify)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("managed run returned %v, want context canceled", err)
	}
	if !stopCalled {
		t.Fatal("signal notification was not stopped")
	}
	if len(gotSignals) != 2 || gotSignals[0] != os.Interrupt || gotSignals[1] != syscall.SIGTERM {
		t.Fatalf("managed signals = %v, want interrupt + SIGTERM", gotSignals)
	}
}

func TestSystemSystemdUnitIsBootNativeAndUnprivileged(t *testing.T) {
	cfg := SystemConfig{
		Config: Config{
			BinaryPath: "/usr/local/bin/dotway",
			StateDir:   "/home/dotway/.config/dotway/agent",
			ServerURL:  "https://mcp-uat.trydotway.com",
		},
		RunAsUser: "dotway",
	}
	identity := linuxSystemIdentity{User: "dotway", Group: "dotway", Home: "/home/dotway", UID: 1001, GID: 1001}
	unit := string(renderSystemSystemd(cfg, identity))
	for _, required := range []string{
		"Description=Dotway Agent (system Headless Core)",
		"User=dotway",
		"Group=dotway",
		`Environment="HOME=/home/dotway"`,
		`Environment="XDG_CONFIG_HOME=/home/dotway/.config"`,
		`WorkingDirectory="/home/dotway/.config/dotway/agent"`,
		`ExecStart="/usr/local/bin/dotway" "service-run"`,
		"RestartPreventExitStatus=78",
		"NoNewPrivileges=true",
		"WantedBy=multi-user.target",
	} {
		if !strings.Contains(unit, required) {
			t.Fatalf("system unit missing %q: %s", required, unit)
		}
	}
	for _, forbidden := range []string{"WantedBy=default.target", "User=root", "--user", "node ", "npm ", "electron"} {
		if strings.Contains(strings.ToLower(unit), strings.ToLower(forbidden)) {
			t.Fatalf("system unit contains forbidden %q: %s", forbidden, unit)
		}
	}
	got, group, err := parseSystemServiceRegistration(unit)
	if err != nil {
		t.Fatal(err)
	}
	if got.Config != cfg.Config || got.RunAsUser != cfg.RunAsUser || group != identity.Group {
		t.Fatalf("parsed system registration=%+v group=%q, want %+v group=%q", got, group, cfg, identity.Group)
	}
}

func TestSystemServiceRegistrationRequiresSingleAccount(t *testing.T) {
	cfg := SystemConfig{
		Config:    Config{BinaryPath: "/usr/local/bin/dotway", StateDir: "/var/lib/dotway", ServerURL: "https://mcp-uat.trydotway.com"},
		RunAsUser: "dotway",
	}
	identity := linuxSystemIdentity{User: "dotway", Group: "dotway", Home: "/home/dotway", UID: 1001, GID: 1001}
	valid := string(renderSystemSystemd(cfg, identity))
	for name, unit := range map[string]string{
		"missing-user":    strings.Replace(valid, "User=dotway\n", "", 1),
		"duplicate-user":  strings.Replace(valid, "User=dotway\n", "User=dotway\nUser=other\n", 1),
		"missing-group":   strings.Replace(valid, "Group=dotway\n", "", 1),
		"duplicate-group": strings.Replace(valid, "Group=dotway\n", "Group=dotway\nGroup=other\n", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := parseSystemServiceRegistration(unit); err == nil {
				t.Fatal("ambiguous or incomplete system account was accepted")
			}
		})
	}
}

func TestValidateLinuxSystemStatePath(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, "state")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	identity := linuxSystemIdentity{User: "fixture", Group: "fixture", Home: root, UID: os.Getuid(), GID: os.Getgid()}
	if err := validateLinuxSystemStatePath(state, identity); err != nil {
		t.Fatalf("valid state path rejected: %v", err)
	}
	if err := os.Chmod(state, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := validateLinuxSystemStatePath(state, identity); err == nil {
		t.Fatal("group-readable state directory was accepted")
	}
	if err := os.Chmod(state, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "state-link")
	if err := os.Symlink(state, link); err != nil {
		t.Fatal(err)
	}
	if err := validateLinuxSystemStatePath(link, identity); err == nil {
		t.Fatal("symlink state directory was accepted")
	}
}

func TestValidateLinuxSystemBinaryRejectsUserOwnedFixture(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "dotway")
	if err := os.WriteFile(binary, []byte("fixture"), 0o755); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		t.Skip("non-root ownership rejection requires the normal unprivileged test runner")
	}
	if err := validateLinuxSystemBinaryPath(binary); err == nil || !strings.Contains(err.Error(), "root-owned") {
		t.Fatalf("user-owned system binary error=%v, want root-owned rejection", err)
	}
}

func TestSystemInstallPreflightRejectsUnprivilegedManager(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("unprivileged preflight requires the normal non-root test runner")
	}
	if err := preflightSystemInstall(); err == nil || !strings.Contains(err.Error(), "requires root") {
		t.Fatalf("unprivileged system install preflight error=%v, want root requirement", err)
	}
}

func TestSystemConfigRequiresExplicitNonEmptyUser(t *testing.T) {
	base := Config{BinaryPath: "/usr/local/bin/dotway", StateDir: "/var/lib/dotway", ServerURL: "https://mcp-uat.trydotway.com"}
	for _, name := range []string{"", " dotway", "dotway ", "dotway\nother"} {
		if err := (SystemConfig{Config: base, RunAsUser: name}).Validate(); err == nil {
			t.Fatalf("invalid run-as user %q accepted", name)
		}
	}
	if err := (SystemConfig{Config: base, RunAsUser: "dotway"}).Validate(); err != nil {
		t.Fatalf("valid run-as user rejected: %v", err)
	}
}
