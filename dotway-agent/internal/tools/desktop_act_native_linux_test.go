//go:build linux && !android

package tools

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
)

// actXterm starts a private X server with a window manager and one xterm that
// writes every line it receives to a file.
func actXterm(t testing.TB, size string) (v *visionRuntime, typed string) {
	t.Helper()
	if os.Getenv("DOTWAY_TEST_XVFB") != "1" {
		t.Skip("set DOTWAY_TEST_XVFB=1 to start the isolated local display fixture")
	}
	dir := t.TempDir()
	typed = filepath.Join(dir, "typed")
	display := ""
	for n := 400; n < 500 && display == ""; n++ {
		if _, err := os.Lstat(fmt.Sprintf("/tmp/.X11-unix/X%d", n)); os.IsNotExist(err) {
			display = fmt.Sprintf(":%d", n)
		}
	}
	start := func(name string, args ...string) {
		cmd := exec.Command(name, args...)
		cmd.Env = append(os.Environ(), "DISPLAY="+display, "WAYLAND_DISPLAY=", "HOME="+dir)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	}
	authority := filepath.Join(dir, "Xauthority")
	host, _ := os.Hostname()
	entry := []byte{1, 0}
	for _, field := range []string{host, display[1:], "MIT-MAGIC-COOKIE-1", rand.Text()[:16]} {
		entry = append(binary.BigEndian.AppendUint16(entry, uint16(len(field))), field...)
	}
	if err := os.WriteFile(authority, entry, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XAUTHORITY", authority)
	start("Xvfb", display, "-screen", "0", size+"x24", "-auth", authority, "-nolisten", "tcp", "-noreset", "-extension", "GLX")
	t.Setenv("DISPLAY", display)
	t.Setenv("XDG_SESSION_TYPE", "x11")
	t.Setenv("WAYLAND_DISPLAY", "")
	wait := func(what string, ok func() bool) {
		for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s did not start", what)
			}
		}
	}
	backend := computer.New()
	wait("Xvfb", func() bool { _, err := backend.Displays(t.Context()); return err == nil })
	start("openbox")
	time.Sleep(300 * time.Millisecond)
	start("xterm", "-geometry", "100x40+60+60", "-sb", "-sl", "2000", "-e", "sh", "-c",
		"seq 1 300 | awk '{for (i = 1; i <= 9; i++) printf \"%s \", ($1*7919*i)%99991; print \"\"}'; while read line; do echo \"$line\" >> '"+typed+"'; echo \"got $line\"; done")
	wait("xterm", func() bool {
		w, err := backend.ActiveWindow(t.Context())
		return err == nil && w.Controllable && w.Width > 300
	})
	time.Sleep(500 * time.Millisecond)
	return &visionRuntime{backend: backend, scopes: deviceGrant{}, blocked: func() bool { return false }, stateRevision: func() int64 { return 1 }}, typed
}

func TestDesktopActInARealWindow(t *testing.T) {
	v, typed := actXterm(t, "1920x1080")
	state, text, picture := act(t, v, nil)
	if picture == nil || picture.Bounds().Dx() != 1440 {
		t.Fatalf("look: %v %s", state, text)
	}
	state, text, _ = act(t, v, actStepsArg(map[string]any{"action": "click", "x": 200, "y": 300},
		map[string]any{"action": "type", "text": "hello dotway"}, map[string]any{"action": "press", "text": "enter"}))
	if state["status"] != "ready" || state["completed"] != 3 {
		t.Fatalf("type: %v %s", state, text)
	}
	if raw, err := os.ReadFile(typed); err != nil || strings.TrimSpace(string(raw)) != "hello dotway" {
		t.Fatalf("the application received %q, %v", raw, err)
	}
	for _, dy := range []int{-600, 300} {
		if state, text, _ = act(t, v, actStepsArg(map[string]any{"action": "scroll", "x": 200, "y": 300, "dy": dy})); state["status"] != "ready" {
			t.Fatalf("scroll %d: %v %s", dy, state, text)
		}
	}
	act(t, v, actStepsArg(map[string]any{"action": "scroll", "x": 200, "y": 300, "dy": 3000}))
	if state, text, _ = act(t, v, actStepsArg(map[string]any{"action": "scroll", "x": 200, "y": 300, "dy": 300})); state["code"] != "SCROLL_UNCONFIRMED" {
		t.Fatalf("scroll past the end: %v %s", state, text)
	}
}

// TestDesktopActTimingReport prints how long the same work takes with both
// tools on the same screen. It only fails when a call fails.
func TestDesktopActTimingReport(t *testing.T) {
	v, _ := actXterm(t, "2560x1440")
	measure := func(name string, run func()) {
		times := []time.Duration{}
		for range 15 {
			started := time.Now()
			run()
			times = append(times, time.Since(started))
		}
		slices.Sort(times)
		t.Logf("%-46s p50 %6.1f ms  p95 %6.1f ms", name, float64(times[7].Microseconds())/1000, float64(times[14].Microseconds())/1000)
	}
	use := func(observe map[string]any, actions ...any) {
		result, err := v.desktopUse(t.Context(), map[string]any{"contract": 2, "actions": actions, "observe": observe})
		if err != nil {
			t.Fatal(err)
		}
		if state := result.(map[string]any)["structuredContent"].(map[string]any); state["status"] != "ready" {
			t.Fatalf("desktop_use: %v", state)
		}
	}
	ready := func(args map[string]any) map[string]any {
		state, text, _ := act(t, v, args)
		if state["status"] != "ready" {
			t.Fatalf("desktop_act: %v %s", state, text)
		}
		return state
	}
	full := map[string]any{"mode": "full", "format": "webp"}
	jpeg := map[string]any{"mode": "full"} // the default since OD-014-02
	var last map[string]any
	measure("look, desktop_use full WebP75 1280", func() {
		use(map[string]any{"mode": "none"}, map[string]any{"type": "observe", "mode": "full", "format": "webp"})
	})
	measure("look, desktop_use full JPEG80 1280", func() { use(map[string]any{"mode": "none"}, map[string]any{"type": "observe", "mode": "full"}) })
	measure("look, desktop_use full JPEG80 1440", func() {
		use(map[string]any{"mode": "none"}, map[string]any{"type": "observe", "mode": "full", "format": "jpeg", "max_edge": 1440})
	})
	measure("look, desktop_act JPEG78 1440", func() { last = ready(nil) })
	t.Logf("desktop_act stages: %v, bytes %v", last["timing_ms"], last["view"].(map[string]any)["bytes"])
	way := 1
	measure("scroll, desktop_use with JPEG", func() { way = -way; use(jpeg, map[string]any{"type": "scroll", "x": 400, "y": 400, "dy": -3 * way}) })
	measure("scroll, desktop_use", func() { way = -way; use(full, map[string]any{"type": "scroll", "x": 400, "y": 400, "dy": -3 * way}) })
	ready(nil)
	way = 1
	measure("scroll, desktop_act", func() {
		way = -way
		ready(actStepsArg(map[string]any{"action": "scroll", "x": 160, "y": 280, "dy": 300 * way}))
	})
	act(t, v, actStepsArg(map[string]any{"action": "scroll", "x": 160, "y": 280, "dy": 3000}))
	letter := 0
	text := func(n int) string { letter++; return strings.Repeat(string(rune('a'+letter%26)), n) }
	measure("type 1 character, desktop_use", func() { use(full, map[string]any{"type": "type", "text": text(1)}) })
	ready(nil)
	measure("type 1 character, desktop_act", func() { ready(actStepsArg(map[string]any{"action": "type", "text": text(1)})) })
	measure("type 20 characters, desktop_use with JPEG", func() { use(jpeg, map[string]any{"type": "type", "text": text(20)}) })
	measure("type 20 characters, desktop_use", func() { use(full, map[string]any{"type": "type", "text": text(20)}) })
	ready(nil)
	measure("type 20 characters, desktop_act", func() { ready(actStepsArg(map[string]any{"action": "type", "text": text(20)})) })
	measure("type and enter, desktop_use with JPEG", func() {
		use(jpeg, map[string]any{"type": "type", "text": text(5)}, map[string]any{"type": "key", "keys": "enter"})
	})
	measure("type and enter, desktop_use", func() {
		use(full, map[string]any{"type": "type", "text": text(5)}, map[string]any{"type": "key", "keys": "enter"})
	})
	ready(nil)
	measure("type and enter, desktop_act", func() {
		ready(actStepsArg(map[string]any{"action": "type", "text": text(5)}, map[string]any{"action": "press", "text": "enter"}))
	})
}
