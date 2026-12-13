package tools

import (
	"context"
	"encoding/json"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

// TestDesktopUseComposite verifies that a client receives an image and the
// result of ordered input in one MCP response, with invalid batches rejected
// before any input is sent.
func TestDesktopUseComposite(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses isolated Linux policy configuration")
	}
	if os.Getenv("DOTWAY_TEST_DESKTOP_USE_CHILD") != "1" {
		child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDesktopUseComposite$")
		child.Env = append(os.Environ(), "DOTWAY_TEST_DESKTOP_USE_CHILD=1", "XDG_CONFIG_HOME="+t.TempDir())
		if out, err := child.CombinedOutput(); err != nil {
			t.Fatalf("desktop use child: %v\n%s", err, out)
		}
		return
	}
	fixture := &desktopUseFixture{desktopFixture: desktopFixture{available: true}}
	registry := visionFixtureRegistry(t, &fixture.desktopFixture)
	// Register a composite handler with the drawing-capable fixture backend.
	if err := registerVisionBackend(registry, fixture); err != nil {
		t.Fatal(err)
	}
	ctx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{Actor: "tester", DeviceID: "fixture", ComputerUse: true})
	actions := []any{
		map[string]any{"type": "wait", "expect_title": "fixture"},
		map[string]any{"type": "click", "x": 1, "y": 2},
		map[string]any{"type": "type", "text": "hello"},
		map[string]any{"type": "draw", "points": []any{[]any{1, 1}, []any{2, 2}}},
	}
	if _, err := registry.Call(ctx, "desktop.use", map[string]any{"actions": append(append([]any{}, actions...), map[string]any{"type": "invalid"})}); err == nil || fixture.draws != 0 {
		t.Fatalf("invalid batch caused input: err=%v draws=%d", err, fixture.draws)
	}
	result, err := registry.Call(ctx, "desktop.use", map[string]any{"actions": actions})
	if err != nil {
		t.Fatal(err)
	}
	data := result.(map[string]any)
	state := data["structuredContent"].(map[string]any)
	if state["status"] != "ready" || state["completed"] != 4 || fixture.draws != 1 || fixture.captures != 1 {
		t.Fatalf("composite result: %#v, draws=%d captures=%d", state, fixture.draws, fixture.captures)
	}
	if len(data["content"].([]any)) != 2 {
		t.Fatal("expected image and text in same MCP response")
	}
	timed, err := registry.Call(ctx, "desktop.use", map[string]any{
		"actions":    []any{map[string]any{"type": "wait", "expect_title": "missing"}},
		"timeout_ms": 120,
	})
	if err != nil || timed.(map[string]any)["isError"] != true || timed.(map[string]any)["structuredContent"].(map[string]any)["status"] != "timeout" || fixture.captures != 1 {
		t.Fatalf("wait timeout leaked a foreign screenshot: err=%v captures=%d", err, fixture.captures)
	}
	recent := registry.Recent(1, "desktop.use", time.Time{})
	if len(recent) != 1 || recent[0].Success {
		t.Fatal("partial error receipt was recorded as success")
	}
	audit, err := os.ReadFile(filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "dotway", "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(audit)), "\n")
	var record map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &record); err != nil || record["outcome"] != "error" {
		t.Fatalf("partial error receipt was not audited as failure: %v %v", record, err)
	}
}

type desktopUseFixture struct {
	desktopFixture
	draws int
}

func (f *desktopUseFixture) ActiveWindow(context.Context) (computer.Window, error) {
	return computer.Window{Title: "fixture", Bounds: computer.Bounds{X: 0, Y: 0, Width: 30, Height: 20}}, nil
}
func (f *desktopUseFixture) Draw(_ context.Context, points []image.Point) error {
	f.draws++
	return nil
}
