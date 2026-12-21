package remote

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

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

// The waiting Golden Control frame retires on this signal. It must be the
// connection's own lifetime, not the lifetime of one finished request.
func TestInvokeCarriesSessionLifetimeBeyondRequest(t *testing.T) {
	registry, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	var done <-chan struct{}
	if err := registry.Register("desktop.use", func(ctx context.Context, _ map[string]any) (any, error) {
		done = engine.ExecutionMetaFromContext(ctx).SessionDone
		return map[string]any{"ok": true}, nil
	}); err != nil {
		t.Fatal(err)
	}
	sessionCtx, stop := context.WithCancel(t.Context())
	defer stop()
	s := &session{done: sessionCtx.Done(), runner: &Runner{registry: registry, identity: Identity{DeviceID: "pc1"}}}
	request, finish := context.WithCancel(sessionCtx)
	s.invoke(request, Frame{Payload: map[string]any{"name": "desktop.use"}})
	finish()
	select {
	case <-done:
		t.Fatal("finishing one request ended the session signal")
	default:
	}
	stop()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("a closed session was not signalled")
	}
}

func TestTransferFailureResponseUsesSafeTypedReasons(t *testing.T) {
	privatePath := "/private/customer/path/report.xlsx"
	permission := &os.PathError{Op: "open", Path: privatePath, Err: os.ErrPermission}
	notFound := &os.PathError{Op: "open", Path: privatePath, Err: os.ErrNotExist}
	for _, tc := range []struct {
		name, op, code, message string
		err                     error
	}{
		{name: "target permission", op: "open_target", err: permission, code: "TARGET_DIRECTORY_UNWRITABLE", message: "transfer destination directory is not writable by the Dotway Agent user"},
		{name: "source permission", op: "open_source", err: permission, code: "SOURCE_UNREADABLE", message: "transfer source is not readable by the Dotway Agent user"},
		{name: "target parent missing", op: "open_target", err: notFound, code: "TARGET_DIRECTORY_NOT_FOUND", message: "transfer destination directory does not exist"},
		{name: "source missing", op: "open_source", err: notFound, code: "SOURCE_NOT_FOUND", message: "transfer source does not exist"},
		{name: "target exists", op: "open_target", err: os.ErrExist, code: "TARGET_EXISTS", message: "transfer destination already exists"},
		{name: "target non-regular", op: "open_target", err: errors.New("target must be a regular file"), code: "TARGET_NOT_REGULAR", message: "transfer destination must be a regular file"},
		{name: "unknown", op: "commit", err: errors.New("private backend detail"), code: "TRANSFER_AGENT_FAILED", message: "transfer failed a local path, file, digest or IO check"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := transferFailureResponse(map[string]any{"op": tc.op}, tc.err)
			if result["isError"] != true {
				t.Fatalf("result not error: %#v", result)
			}
			structured, _ := result["structuredContent"].(map[string]any)
			if structured["code"] != tc.code || structured["retryable"] != false {
				t.Fatalf("structured=%#v", structured)
			}
			content, _ := result["content"].([]any)
			text, _ := content[0].(map[string]any)["text"].(string)
			if text != tc.message || strings.Contains(text, privatePath) || strings.Contains(text, "private backend detail") {
				t.Fatalf("unsafe/wrong message %q", text)
			}
		})
	}
}
