package tools

import (
	"errors"
	"strings"
	"testing"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

func TestDesktopExactReadbackDepthAndWindowGuard(t *testing.T) {
	for _, args := range []map[string]any{
		{"role": "edit", "max_depth": 64},
		{"name": "Server URL", "max_depth": 64},
		{"role": "button", "name": "Continue", "max_depth": 64},
		{"role": "edit", "name": "Server URL", "max_depth": 65},
		{"role": "edit", "name": "Server URL", "expected_window_id": "invalid"},
	} {
		if _, err := parseSemanticQuery(args); err == nil {
			t.Fatalf("invalid query accepted: %v", args)
		}
	}
	v, f, _ := newSemanticFixture()
	ctx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{DeviceID: "device", Actor: "readback"})
	owner := f.window
	element := f.found[0]
	element.Name = "Server URL"
	f.found = []computer.SemanticElement{element}
	f.read = computer.SemanticValue{Element: element, Text: "https://example.invalid/mcp"}
	args := map[string]any{"role": "edit", "name": "Server URL", "max_depth": 64, "limit": 2, "expected_window_id": strings.Repeat("f", 32)}
	if _, err := v.desktopFindElements(ctx, args); !errors.Is(err, computer.ErrScopeDenied) || f.query.Role != "" {
		t.Fatalf("foreign window lookup dispatched: %v %+v", err, f.query)
	}
	args["expected_window_id"] = owner.WindowID
	result, err := v.desktopFindElements(ctx, args)
	if err != nil {
		t.Fatal(err)
	}
	rows := result.(map[string]any)["structuredContent"].(map[string]any)["elements"].([]map[string]any)
	if len(rows) != 1 || f.query.MaxDepth != 64 || f.query.Limit != 2 {
		t.Fatalf("narrow query lost: %+v / %+v", rows, f.query)
	}
	ref := rows[0]["element_ref"].(string)
	if result, err := v.desktopReadValue(ctx, map[string]any{"element_ref": ref}); err != nil || result.(map[string]any)["structuredContent"].(map[string]any)["value"] != f.read.Text {
		t.Fatalf("exact field read failed: %v %v", result, err)
	}

	// Even the same browser process and application scope are not enough
	// when a different native window is in front.
	other := owner
	other.WindowID = strings.Repeat("d", 32)
	f.activeWindow = func() computer.Window { return other }
	if _, err := v.desktopReadValue(ctx, map[string]any{"element_ref": ref}); err == nil {
		t.Fatal("read crossed an exact native window boundary")
	}
}

func TestDesktopExactReadbackNeverReadsAmbiguousMatches(t *testing.T) {
	v, f, _ := newSemanticFixture()
	ctx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{DeviceID: "device", Actor: "readback"})
	one := f.found[0]
	one.Name = "Server URL"
	two := one
	two.NativeID = "different-edit"
	f.found = []computer.SemanticElement{one, two}
	args := map[string]any{"role": "edit", "name": "Server URL", "limit": 1, "max_depth": 64}
	if _, err := v.desktopFindElements(ctx, args); err == nil {
		t.Fatal("ambiguous results truncated to one")
	}
	args["limit"] = 2
	result, err := v.desktopFindElements(ctx, args)
	if err != nil {
		t.Fatal(err)
	}
	rows := result.(map[string]any)["structuredContent"].(map[string]any)["elements"].([]map[string]any)
	if len(rows) != 2 {
		t.Fatalf("wanted both matches, got %d", len(rows))
	}
	for _, row := range rows {
		if _, err := v.desktopReadValue(ctx, map[string]any{"element_ref": row["element_ref"]}); err == nil {
			t.Fatal("ambiguous edit read")
		}
	}
	if f.readCount != 0 {
		t.Fatal("provider received ambiguous value read")
	}
	two.NativeID = one.NativeID
	f.found = []computer.SemanticElement{one, two}
	if _, err := v.desktopFindElements(ctx, args); err == nil {
		t.Fatal("duplicate NativeID accepted")
	}
	if _, err := v.desktopReadValue(ctx, map[string]any{"element_ref": rows[0]["element_ref"]}); err == nil {
		t.Fatal("previous reference survived failed exact search")
	}
}
