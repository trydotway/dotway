package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dotway.dev/agent/internal/engine"
	"dotway.dev/agent/internal/tools"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestCompletePostResponseCancelsOnlyDisconnectAction(t *testing.T) {
	for _, tc := range []struct {
		name       string
		action     engine.PostResponseAction
		sendErr    error
		wantCancel bool
	}{
		{name: "none", action: engine.PostResponseNone},
		{name: "unknown", action: engine.PostResponseAction("unknown")},
		{name: "disconnect-after-success", action: engine.PostResponseDisconnectSession, wantCancel: true},
		{name: "disconnect-after-write-failure", action: engine.PostResponseDisconnectSession, sendErr: errors.New("write failed"), wantCancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			s := &session{stopSession: cancel}
			s.completePostResponse(tc.action, tc.sendErr)
			select {
			case <-ctx.Done():
				if !tc.wantCancel {
					t.Fatal("session was cancelled for a non-disconnect action")
				}
			case <-time.After(50 * time.Millisecond):
				if tc.wantCancel {
					t.Fatal("disconnect action did not cancel the session")
				}
			}
			if got := s.disconnectRequested.Load(); got != tc.wantCancel {
				t.Fatalf("disconnectRequested=%t, want %t", got, tc.wantCancel)
			}
			// The lifecycle action remains one-shot if another response races in.
			s.completePostResponse(engine.PostResponseDisconnectSession, nil)
			if !s.disconnectRequested.Load() {
				t.Fatal("disconnect marker was lost")
			}
		})
	}
}

func TestRemoteShutdownReceiptPrecedesTransportClose(t *testing.T) {
	stateDir := t.TempDir()
	id, err := LoadOrCreateIdentity(stateDir, true)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if err = tools.RegisterAgentLifecycle(registry, func(context.Context) error {
		if err := WriteConnectionIntent(stateDir, "stopped"); err != nil {
			return err
		}
		return WriteLifecycle(stateDir, "stopping", map[string]any{
			"reason":                    "remote_agent_disconnect",
			"operating_system_shutdown": false,
			"enrollment_preserved":      true,
		})
	}); err != nil {
		t.Fatal(err)
	}

	resultCh := make(chan Frame, 1)
	closedCh := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			closedCh <- err
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "fixture complete")
		var heartbeat Frame
		if err = wsjson.Read(r.Context(), conn, &heartbeat); err != nil {
			closedCh <- err
			return
		}
		if heartbeat.Type != "heartbeat" {
			closedCh <- errors.New("first Agent frame was not heartbeat")
			return
		}
		requestID := strings.Repeat("d", 32)
		request := Frame{
			Type: "request", ID: requestID, Method: http.MethodPost, Endpoint: "call",
			BoundDevice: id.DeviceID,
			Payload:     map[string]any{"name": "shutdown", "arguments": map[string]any{}},
		}
		if err = wsjson.Write(r.Context(), conn, request); err != nil {
			closedCh <- err
			return
		}
		var result Frame
		if err = wsjson.Read(r.Context(), conn, &result); err != nil {
			closedCh <- err
			return
		}
		resultCh <- result
		var next Frame
		err = wsjson.Read(r.Context(), conn, &next)
		if err == nil {
			closedCh <- errors.New("Agent kept the transport open after shutdown receipt")
			return
		}
		closedCh <- err
	}))
	defer server.Close()

	runner, err := NewRunner(Config{
		ServerURL: server.URL, StateDir: stateDir, Heartbeat: time.Minute,
		AgentVersion: "test", RuntimeVersion: "test-runtime",
	}, id, registry)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err = runner.Run(ctx); err != nil {
		t.Fatalf("Runner.Run after remote shutdown = %v, want nil", err)
	}

	select {
	case result := <-resultCh:
		if result.Type != "result" || result.ID != strings.Repeat("d", 32) || result.Response == nil {
			t.Fatalf("shutdown result frame=%+v", result)
		}
		raw, _ := json.Marshal(result.Response)
		if bytes.Contains(raw, []byte("_dotway_internal_post_response_action")) {
			t.Fatalf("internal post-response marker leaked to Gateway: %s", raw)
		}
		structured, _ := result.Response["structuredContent"].(map[string]any)
		if structured["status"] != "disconnecting" || structured["operating_system_shutdown"] != false ||
			structured["enrollment_preserved"] != true || structured["device_identity_preserved"] != true {
			t.Fatalf("shutdown receipt=%+v", structured)
		}
	case <-time.After(time.Second):
		t.Fatal("Gateway fixture did not receive shutdown receipt")
	}
	select {
	case err = <-closedCh:
		if err == nil {
			t.Fatal("fixture reported no transport close error")
		}
	case <-time.After(time.Second):
		t.Fatal("Agent transport did not close after shutdown receipt")
	}

	intent, err := ReadConnectionIntent(stateDir)
	if err != nil || intent.Desired != "stopped" {
		t.Fatalf("connection intent=%q err=%v, want stopped", intent.Desired, err)
	}
	lifecycleRaw, err := os.ReadFile(filepath.Join(stateDir, "lifecycle.json"))
	if err != nil {
		t.Fatal(err)
	}
	var lifecycle map[string]any
	if err = json.Unmarshal(lifecycleRaw, &lifecycle); err != nil {
		t.Fatal(err)
	}
	details, _ := lifecycle["details"].(map[string]any)
	if lifecycle["state"] != "stopped" || details["reason"] != "remote_agent_disconnect" ||
		details["operating_system_shutdown"] != false || details["enrollment_preserved"] != true {
		t.Fatalf("final lifecycle=%+v", lifecycle)
	}
}
