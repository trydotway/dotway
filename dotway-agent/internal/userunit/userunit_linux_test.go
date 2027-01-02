//go:build linux && !android

package userunit

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestServiceGroup(t *testing.T) {
	const user = "0::/user.slice/user-1000.slice/user@1000.service/app.slice/"
	for text, want := range map[string]bool{
		user + "dotway-agent.service\n":                                  true,
		user + "app-org.gnome.Terminal.slice/vte-spawn-1.scope":          false,
		user + "dotway-app-abc.service\n":                                false, // started by this package
		"0::/user.slice/user-1000.slice/session-3.scope\n":               false,
		"0::/system.slice/dotway-agent.service\n":                        false,
		"12:pids:/x\n0::/user.slice/user@1.service/dotway-agent.service": true,
		"": false,
	} {
		if got := serviceGroup(text); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
}

func TestPropertiesKeepArgumentsAndDropTheServiceOfTheAgent(t *testing.T) {
	p := Program{Path: "/usr/bin/app", Args: []string{"--name=$HOME", "a b"}, Env: []string{"WAYLAND_DISPLAY=wayland-0", "INVOCATION_ID=1", "LANG=vi_VN.UTF-8"}}
	for _, property := range p.properties() {
		switch property.Name {
		case "Environment":
			if got := property.Value.Value().([]string); !slices.Equal(got, []string{"WAYLAND_DISPLAY=wayland-0", "LANG=vi_VN.UTF-8"}) {
				t.Errorf("%q", got)
			}
		case "ExecStart":
			got := property.Value.Value().([]unitCommand)
			if len(got) != 1 || got[0].Path != "/usr/bin/app" || got[0].Skip || !slices.Equal(got[0].Args, []string{"/usr/bin/app", "--name=$$HOME", "a b"}) {
				t.Errorf("%+v", got)
			}
		}
	}
}

func TestWithoutABusNothingStarts(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(t.TempDir(), "none"))
	if err := Start(t.Context(), Program{Path: "/bin/true"}); !errors.Is(err, ErrNoManager) {
		t.Fatal(err)
	}
}

// Needs the systemd of a signed-in user, so it runs only where it is asked for.
func TestNativePrograms(t *testing.T) {
	if os.Getenv("DOTWAY_NATIVE_SYSTEMD_TEST") != "1" {
		t.Skip("needs a systemd user session")
	}
	t.Logf("inside a service: %v", Inside())
	file := filepath.Join(t.TempDir(), "said")
	script := `{ printf '%s\n' "$1"; cat /proc/self/cgroup; grep NoNewPrivs /proc/self/status; cat /proc/self/attr/current; ls / | head -1; } > "$0"; mv "$0" "$0.done"; sleep 0.3`
	begin := time.Now()
	if err := Start(t.Context(), Program{Path: "/bin/sh", Args: []string{"-c", script, file, "$HOME stays"}, Env: os.Environ()}); err != nil {
		t.Fatal(err)
	}
	t.Logf("started after %s", time.Since(begin))
	var raw []byte
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if raw, _ = os.ReadFile(file + ".done"); len(raw) > 0 {
			break
		}
	}
	text := string(raw)
	t.Log(text)
	if !strings.HasPrefix(text, "$HOME stays\n") || !strings.Contains(text, "/app.slice/dotway-app-") || !strings.Contains(text, "NoNewPrivs:\t0") {
		t.Fatal("not a program of its own")
	}
	if err := Start(t.Context(), Program{Path: "/nonexistent/app"}); err == nil {
		t.Fatal("a program that is not there started")
	}

	output := filepath.Join(t.TempDir(), "output")
	if err := os.WriteFile(output, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Run(t.Context(), Program{Path: "/bin/sh", Args: []string{"-c", "echo one; sleep 0.2; echo two >&2"}, Env: os.Environ()}, output); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(output); string(raw) != "one\ntwo\n" {
		t.Fatalf("%q", raw)
	}
	if err := Run(t.Context(), Program{Path: "/bin/sh", Args: []string{"-c", "exit 3"}}, output); !errors.Is(err, ErrFailed) {
		t.Fatal(err)
	}
}
