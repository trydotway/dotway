package remote

import (
	"context"
	"fmt"
	"testing"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

func TestInvokePreservesComputerUnavailableCode(t *testing.T) {
	registry, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if err = registry.Register("desktop.use", func(context.Context, map[string]any) (any, error) {
		return nil, fmt.Errorf("%w: synthetic headless fixture", computer.ErrUnavailable)
	}); err != nil {
		t.Fatal(err)
	}
	s := &session{runner: &Runner{
		identity: Identity{DeviceID: "pcfixture"},
		registry: registry,
	}}
	result := s.invoke(t.Context(), Frame{Payload: map[string]any{
		"name":      "desktop.use",
		"arguments": map[string]any{},
	}})
	if result["isError"] != true {
		t.Fatalf("unavailable desktop call did not remain an error: %#v", result)
	}
	structured, _ := result["structuredContent"].(map[string]any)
	if structured["code"] != "UNAVAILABLE" || structured["retryable"] != false {
		t.Fatalf("unavailable desktop code was collapsed: %#v", result)
	}
}

// Only the Gateway-authored frame grant marks a request as authorized for
// Computer Use; tool arguments cannot, and its absence keeps a typed code.
func TestInvokeComputerUseGrantComesOnlyFromFrame(t *testing.T) {
	registry, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	var seen []bool
	if err = registry.Register("desktop.use", func(ctx context.Context, _ map[string]any) (any, error) {
		granted := engine.ExecutionMetaFromContext(ctx).ComputerUse
		seen = append(seen, granted)
		if !granted {
			return nil, computer.ErrComputerUseDisabled
		}
		return map[string]any{"ok": true}, nil
	}); err != nil {
		t.Fatal(err)
	}
	s := &session{runner: &Runner{identity: Identity{DeviceID: "pcfixture"}, registry: registry}}
	call := func(frame Frame) map[string]any {
		frame.Payload = map[string]any{"name": "desktop.use", "arguments": map[string]any{
			"computer_use": true, "grants": []any{"computer_use"},
		}}
		return s.invoke(t.Context(), frame)
	}
	denied := call(Frame{})
	structured, _ := denied["structuredContent"].(map[string]any)
	if denied["isError"] != true || structured["code"] != "COMPUTER_USE_DISABLED" {
		t.Fatalf("argument-supplied grant was accepted or code collapsed: %#v", denied)
	}
	if other := call(Frame{Grants: []string{"connect"}}); other["isError"] != true {
		t.Fatalf("unrelated grant authorized Computer Use: %#v", other)
	}
	if ok := call(Frame{Grants: []string{GrantComputerUse}}); ok["ok"] != true {
		t.Fatalf("Gateway grant was not honored: %#v", ok)
	}
	if len(seen) != 3 || seen[0] || seen[1] || !seen[2] {
		t.Fatalf("grant visibility = %v", seen)
	}
}
