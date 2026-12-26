package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestInstallerActionModes(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want installerOptions
	}{
		{"double_click", nil, installerOptions{"install", true}},
		{"explicit_install", []string{"--install"}, installerOptions{"install", false}},
		{"legacy_single_dash", []string{"-install"}, installerOptions{"install", false}},
		{"no_launch", []string{"--no-launch"}, installerOptions{"install", false}},
		{"install_no_launch", []string{"--install", "--no-launch"}, installerOptions{"install", false}},
		{"launch", []string{"--launch"}, installerOptions{"install", true}},
		{"install_launch", []string{"--install", "--launch"}, installerOptions{"install", true}},
		{"rollback", []string{"--rollback"}, installerOptions{"rollback", false}},
		{"rollback_launch", []string{"--rollback", "--launch"}, installerOptions{"rollback", true}},
		{"rollback_no_launch", []string{"--rollback", "--no-launch"}, installerOptions{"rollback", false}},
		{"uninstall", []string{"--uninstall"}, installerOptions{"uninstall", false}},
		{"help", []string{"--help"}, installerOptions{"help", false}},
		{"short_help", []string{"-h"}, installerOptions{"help", false}},
		{"version", []string{"--version"}, installerOptions{"version", false}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseInstallerOptions(tc.args)
			if err != nil || got != tc.want {
				t.Fatalf("options=%+v err=%v want=%+v", got, err, tc.want)
			}
		})
	}
}

func TestInstallerRejectsConflictingOrAmbiguousArguments(t *testing.T) {
	cases := [][]string{
		{"--install", "--rollback"}, {"--uninstall", "--install"}, {"--launch", "--no-launch"},
		{"--uninstall", "--launch"}, {"--uninstall", "--no-launch"}, {"--version", "--install"},
		{"--version", "--launch"}, {"--help", "--install"}, {"--help", "--no-launch"},
		{"--install=false"}, {"--launch=false"}, {"--no-launch=false"}, {"--unknown"}, {"extra"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			if _, err := parseInstallerOptions(args); err == nil {
				t.Fatalf("accepted ambiguous invocation %q", args)
			}
		})
	}
}

func TestInstallerAutostartPreservesApprovedArguments(t *testing.T) {
	exe := "C:\\Users\\QA User\\AppData\\Local\\Programs\\dotway\\dotway.exe"
	state := "C:\\Users\\QA User\\AppData\\Roaming\\dotway\\uat-agent"
	agent := "C:\\Users\\QA User\\AppData\\Local\\Programs\\dotway\\dotway-agent.exe"
	// Existing Run values predate this serializer: quoted paths, unquoted URL
	// values and ordinary option tokens must remain compatible independently.
	existing := "\"" + exe + "\" --state-dir \"" + state + "\" --server https://uat.example.test --portal https://uat.example.test/portal"
	existingArgs := []string{"--state-dir", state, "--server", "https://uat.example.test", "--portal", "https://uat.example.test/portal"}
	if got, ok := desktopAutostartArguments(exe, existing); !ok || !reflect.DeepEqual(got, existingArgs) {
		t.Fatalf("existing Run arguments changed: %q %v", got, ok)
	}
	cases := [][]string{
		nil,
		{"--state-dir", state, "--server", "https://uat.example.test", "--portal", "https://uat.example.test/portal"},
		{"-state-dir=" + state, "-server=https://uat.example.test", "-portal=https://uat.example.test/portal"},
		{"--agent", agent, "--state-dir", state + "\\", "--server", "http://127.0.0.1:8080"},
	}
	for i, args := range cases {
		command := desktopAutostartCommand(exe, args...)
		value, ok := desktopRunValue("\r\nHKEY_CURRENT_USER\\Software\\Microsoft\\Windows\\CurrentVersion\\Run\r\n    dotway    REG_SZ    " + command + "\r\n")
		if !ok || value != command {
			t.Fatalf("case %d registry command changed: %q", i, value)
		}
		got, ok := desktopAutostartArguments(exe, value)
		if !ok || !reflect.DeepEqual(got, args) {
			t.Fatalf("case %d arguments changed: got=%q want=%q ok=%v", i, got, args, ok)
		}
		if again, ok := desktopAutostartArguments(exe, desktopAutostartCommand(exe, got...)); !ok || !reflect.DeepEqual(again, args) {
			t.Fatalf("case %d rewrite lost arguments: %q %v", i, again, ok)
		}
	}
}

func TestInstallerAutostartMigratesLegacyProdArguments(t *testing.T) {
	exe := "C:\\Users\\QA\\AppData\\Local\\Programs\\dotway\\dotway.exe"
	legacy := "C:\\Users\\QA\\AppData\\Local\\Programs\\dotway-prod\\dotway.exe"
	state := "C:\\Users\\QA\\AppData\\Roaming\\Dotway\\ProdAgent"
	want := []string{"--state-dir", state, "--server", "https://mcp.trydotway.com", "--portal", "https://trydotway.com"}
	command := desktopAutostartCommand(legacy, want...)
	got, ok := desktopAutostartArgumentsForInstall(exe, command)
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("legacy migration args=%q ok=%v want=%q", got, ok, want)
	}

	legacyAgent := "C:\\Users\\QA\\AppData\\Local\\Programs\\dotway-prod\\dotway-agent.exe"
	if got, ok := desktopAutostartArgumentsForInstall(exe, desktopAutostartCommand(legacy, "--agent", legacyAgent)); ok || got != nil {
		t.Fatal("migrated explicit legacy Agent override")
	}
	if got, ok := desktopAutostartArgumentsForInstall(exe, desktopAutostartCommand("C:\\Other\\dotway.exe", "--server", "https://mcp.trydotway.com")); ok || got != nil {
		t.Fatal("migrated unrelated executable")
	}
}

func TestInstallerAutostartIgnoresUnrelatedOrInvalidCommands(t *testing.T) {
	exe := "C:\\Users\\QA\\AppData\\Local\\Programs\\dotway\\dotway.exe"
	cases := []string{
		desktopAutostartCommand("C:\\Other\\dotway.exe", "--server", "https://uat.example.test"),
		desktopAutostartCommand(exe, "--agent", "C:\\Other\\agent.exe"),
		desktopAutostartCommand(exe, "--state-dir", "relative-state"),
		desktopAutostartCommand(exe, "--server", "file:///fixture"),
		desktopAutostartCommand(exe, "--server", "https://user:fixture@example.test"),
		desktopAutostartCommand(exe, "--server", "https://uat.example.test", "--server", "https://other.example.test"),
		desktopAutostartCommand(exe, "--unknown", "fixture"),
		desktopAutostartCommand(exe, "--state-dir"),
		desktopAutostartCommand(exe) + " \"unterminated", desktopAutostartCommand(exe) + "\r\n",
	}
	for i, command := range cases {
		if args, ok := desktopAutostartArguments(exe, command); ok || args != nil {
			t.Fatalf("case %d accepted invalid startup command", i)
		}
	}
	if _, ok := desktopRunValue("    other    REG_SZ    " + desktopAutostartCommand(exe)); ok {
		t.Fatal("accepted unrelated registry value")
	}
}

func TestInstallerWindowsArgumentRoundTrip(t *testing.T) {
	argv := []string{"", "plain", "two words", "tab\tvalue", "C:\\space path\\", "quoted\"value", "slashes\\\\\\\"quote", "Tiếng Việt"}
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		quoted[i] = quoteDesktopWindowsArg(arg)
	}
	got, err := splitDesktopWindowsCommand(strings.Join(quoted, " "))
	if err != nil || !reflect.DeepEqual(got, argv) {
		t.Fatalf("argv=%q err=%v want=%q", got, err, argv)
	}
}

func TestInertInstallerDefaultLaunchAndHeadlessCompatibility(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux-host inert replay; never modifies Windows Run registry")
	}
	const version = "0.2.0-qa.launch.1"
	setup := buildLaunchingSetupFixture(t, version)
	cases := []struct {
		name   string
		args   []string
		launch bool
	}{
		{"double_click", nil, true}, {"install", []string{"--install"}, false},
		{"no_launch", []string{"--no-launch"}, false}, {"install_launch", []string{"--install", "--launch"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			local := t.TempDir()
			marker := filepath.Join(local, "launched.json")
			invokeLaunchingSetup(t, setup, local, marker, 0, tc.args...)
			target := filepath.Join(local, "Programs", "dotway")
			if raw, err := os.ReadFile(filepath.Join(target, "VERSION")); err != nil || string(raw) != version+"\n" {
				t.Fatalf("installation missing: %q %v", raw, err)
			}
			if tc.launch {
				got := awaitInertDesktop(t, marker)
				if got.Exe != filepath.Join(target, "dotway.exe") || got.Dir != target || len(got.Args) != 0 {
					t.Fatalf("wrong launch: %+v", got)
				}
			} else {
				// Observe the tiny inert program long enough to catch an accidental
				// launch after setup itself has returned.
				timer := time.NewTimer(250 * time.Millisecond)
				defer timer.Stop()
				select {
				case <-timer.C:
				case <-t.Context().Done():
					t.Fatal(t.Context().Err())
				}
				if _, err := os.Stat(marker); !os.IsNotExist(err) {
					t.Fatalf("headless setup launched Desktop: %v", err)
				}
			}
		})
	}
	t.Run("information_and_invalid_args_do_not_install", func(t *testing.T) {
		for _, args := range [][]string{{"--help"}, {"--version"}, {"--install", "--rollback"}, {"--launch", "--no-launch"}, {"--uninstall", "--launch"}} {
			local := filepath.Join(t.TempDir(), "absent-local")
			exit := 2
			if args[0] == "--help" || args[0] == "--version" {
				exit = 0
			}
			invokeLaunchingSetup(t, setup, local, filepath.Join(local, "marker.json"), exit, args...)
			if _, err := os.Stat(local); !os.IsNotExist(err) {
				t.Fatalf("%q touched install state: %v", args, err)
			}
		}
	})
	// Compile the exact template/helper for Windows without executing it.
	cmd := exec.CommandContext(t.Context(), "go", "build", "-o", filepath.Join(filepath.Dir(setup), "fixture-windows.exe"), "setup.go", "installer_autostart.go")
	cmd.Dir = filepath.Dir(setup)
	cmd.Env = append(os.Environ(), "GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=0")
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Windows template compile: %v: %s", err, raw)
	}
}

func TestInertInstallerRollbackLaunch(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux-host inert replay")
	}
	const before, after = "0.2.0-qa.launch.1", "0.2.0-qa.launch.2"
	first, second := buildLaunchingSetupFixture(t, before), buildLaunchingSetupFixture(t, after)
	local := t.TempDir()
	marker := filepath.Join(local, "rollback-launch.json")
	sentinel := filepath.Join(local, "user-state.txt")
	writeFixtureFile(t, sentinel, "preserve user state")
	invokeLaunchingSetup(t, first, local, marker, 0, "--install")
	invokeLaunchingSetup(t, second, local, marker, 0, "--install")
	invokeLaunchingSetup(t, second, local, marker, 0, "--rollback", "--launch")
	got := awaitInertDesktop(t, marker)
	target := filepath.Join(local, "Programs", "dotway")
	if got.Exe != filepath.Join(target, "dotway.exe") {
		t.Fatalf("rollback launched wrong path: %+v", got)
	}
	if raw, err := os.ReadFile(filepath.Join(target, "VERSION")); err != nil || string(raw) != before+"\n" {
		t.Fatalf("rollback version=%q err=%v", raw, err)
	}
	if raw, err := os.ReadFile(sentinel); err != nil || string(raw) != "preserve user state" {
		t.Fatalf("user state changed: %q %v", raw, err)
	}
}

type inertDesktopLaunch struct {
	Exe  string
	Dir  string
	Args []string
}

func awaitInertDesktop(t *testing.T, marker string) inertDesktopLaunch {
	t.Helper()
	deadline, tick := time.NewTimer(3*time.Second), time.NewTicker(10*time.Millisecond)
	defer deadline.Stop()
	defer tick.Stop()
	for {
		if raw, err := os.ReadFile(marker); err == nil {
			var got inertDesktopLaunch
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			return got
		}
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatal("installed inert Desktop did not start")
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		}
	}
}

func invokeLaunchingSetup(t *testing.T, setup, local, marker string, exit int, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), setup, args...)
	cmd.Env = append(os.Environ(), "LOCALAPPDATA="+local, "DOTWAY_INERT_LAUNCH_MARKER="+marker)
	raw, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			code = e.ExitCode()
		} else {
			t.Fatal(err)
		}
	}
	if code != exit {
		t.Fatalf("setup %q exit=%d want=%d: %s", args, code, exit, raw)
	}
}

func buildLaunchingSetupFixture(t *testing.T, version string) string {
	t.Helper()
	dir := t.TempDir()
	template, err := installerTemplate.ReadFile("windows_installer.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, filepath.Join(dir, "setup.go"), string(template))
	helper, err := os.ReadFile("installer_autostart.go")
	if err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, filepath.Join(dir, "installer_autostart.go"), string(helper))
	// This executable has no GUI and only writes an atomic marker inside the
	// fixture's temporary directory. It cannot contact a service or run Desktop.
	source := "package main\nimport (\"encoding/json\"; \"os\")\nfunc main() {\nmarker:=os.Getenv(\"DOTWAY_INERT_LAUNCH_MARKER\")\nif marker==\"\" { return }\nexe,_:=os.Executable()\ndir,_:=os.Getwd()\nraw,_:=json.Marshal(struct{Exe string; Dir string; Args []string}{exe,dir,os.Args[1:]})\nif os.WriteFile(marker+\".tmp\",raw,0600)==nil { _=os.Rename(marker+\".tmp\",marker) }\n}\n"
	writeFixtureFile(t, filepath.Join(dir, "inert.go"), source)
	cmd := exec.CommandContext(t.Context(), "go", "build", "-o", filepath.Join(dir, "dotway.exe"), "inert.go")
	cmd.Dir = dir
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("inert Desktop build: %v: %s", err, raw)
	}
	files := []string{filepath.Join(dir, "dotway.exe")}
	for _, name := range []string{"dotway-agent.exe", "THIRD_PARTY_NOTICES.txt", "CORE_THIRD_PARTY_NOTICES.txt"} {
		path := filepath.Join(dir, name)
		writeFixtureFile(t, path, "inert fixture "+name+" "+version)
		files = append(files, path)
	}
	if err := makePayloadZip(filepath.Join(dir, "payload.zip"), releaseIdentity{Version: version, Revision: strings.Repeat("a", 40)}, files); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "fixture-setup")
	cmd = exec.CommandContext(t.Context(), "go", "build", "-ldflags", "-X main.releaseVersion="+version, "-o", out, "setup.go", "installer_autostart.go")
	cmd.Dir = dir
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("setup fixture build: %v: %s", err, raw)
	}
	return out
}
