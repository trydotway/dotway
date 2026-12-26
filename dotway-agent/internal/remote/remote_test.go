package remote

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"dotway.dev/agent/internal/engine"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestIdentityStableAndLegacyMigration(t *testing.T) {
	source := t.TempDir()
	first, err := LoadOrCreateIdentity(source, true)
	if err != nil {
		t.Fatal(err)
	}
	second, err := LoadOrCreateIdentity(source, false)
	if err != nil {
		t.Fatal(err)
	}
	if first.DeviceID != second.DeviceID || first.PublicKey != second.PublicKey {
		t.Fatal("Dotway identity changed across reload")
	}
	pairing := Pairing{Server: "https://mcp.example.test", DeviceID: first.DeviceID, RequestID: "request-one"}
	if err := SavePairing(source, pairing); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "dotway")
	migration, err := MigrateLegacyState(target, source)
	if err != nil {
		t.Fatal(err)
	}
	if !migration.Migrated || len(migration.Files) != 2 {
		t.Fatalf("unexpected migration result: %+v", migration)
	}
	migrated, err := LoadOrCreateIdentity(target, false)
	if err != nil {
		t.Fatal(err)
	}
	if migrated.DeviceID != first.DeviceID {
		t.Fatal("migration changed the enrolled device identity")
	}
	if _, err := os.Stat(filepath.Join(target, "migration.json")); err != nil {
		t.Fatal(err)
	}
}

func TestEnrollmentBeginAndApproval(t *testing.T) {
	stateDir := t.TempDir()
	identity, err := LoadOrCreateIdentity(stateDir, true)
	if err != nil {
		t.Fatal(err)
	}
	var statusCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/enrollment/begin":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"request_id": "request-1", "expires": time.Now().Add(time.Minute).Format(time.RFC3339),
				"code": "abc123def456", "auth_context": "ctx-0123456789abcdef0123456789abcdef", // gitleaks:allow
			})
		case "/api/v3/enrollment/status":
			statusCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"request_id": "request-1", "status": "approved",
				"auth_context":       "ctx-0123456789abcdef0123456789abcdef",
				"owner_binding":      "own-0123456789abcdef0123456789abcdef",
				"enrollment_binding": "enr-0123456789abcdef0123456789abcdef",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := NewClient(Config{ServerURL: server.URL, StateDir: stateDir}, identity)
	if err != nil {
		t.Fatal(err)
	}
	enrollment, err := client.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if enrollment.Code != "abc123def456" || !strings.Contains(enrollment.VerificationURL, "ABC123DEF456") {
		t.Fatalf("unexpected enrollment: %+v", enrollment)
	}
	approved, err := client.WaitApproved(t.Context(), enrollment.Pairing)
	if err != nil {
		t.Fatal(err)
	}
	if statusCalls != 1 || approved.OwnerBinding == "" || approved.EnrollmentBinding == "" {
		t.Fatalf("approval bindings not persisted: %+v", approved)
	}
}

func TestSignedTransportCatalogRoutingAndCancellation(t *testing.T) {
	stateDir := t.TempDir()
	identity, err := LoadOrCreateIdentity(stateDir, true)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	heartbeatCh := make(chan Frame, 1)
	if err := registry.Register("read_file", func(ctx context.Context, args map[string]any) (any, error) {
		if args["block"] == true {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return map[string]any{"content": []any{map[string]any{"type": "text", "text": "transport-ok"}}}, nil
	}); err != nil {
		t.Fatal(err)
	}

	publicRaw, _ := base64.RawURLEncoding.DecodeString(identity.PublicKey)
	resultCh := make(chan Frame, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		message := strings.Join([]string{
			"DOTB-V3-CONNECT", r.Header.Get("X-DOTB-Device"),
			r.Header.Get("X-DOTB-Timestamp"), r.Header.Get("X-DOTB-Nonce"),
		}, string([]byte{10}))
		signature, _ := base64.RawURLEncoding.DecodeString(r.Header.Get("X-DOTB-Signature"))
		if !ed25519.Verify(ed25519.PublicKey(publicRaw), []byte(message), signature) {
			http.Error(w, "invalid proof", http.StatusUnauthorized)
			return
		}
		if r.Header.Get("X-DOTB-Capability-Protocol") != CapabilityProtocol {
			http.Error(w, "invalid protocol", http.StatusUpgradeRequired)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "test complete")
		var heartbeat Frame
		if err := wsjson.Read(r.Context(), conn, &heartbeat); err != nil || heartbeat.Type != "heartbeat" {
			return
		}
		heartbeatCh <- heartbeat
		requests := []Frame{
			{Type: "request", ID: strings.Repeat("a", 32), Method: "GET", Endpoint: "tools", BoundDevice: identity.DeviceID},
			{Type: "request", ID: strings.Repeat("b", 32), Method: "POST", Endpoint: "call", BoundDevice: "pcwrongwrongwrongwrong", Payload: map[string]any{"name": "read_file"}},
			{Type: "request", ID: strings.Repeat("c", 32), Method: "POST", Endpoint: "call", BoundDevice: identity.DeviceID, Payload: map[string]any{"name": "read_file", "arguments": map[string]any{"block": true}}},
		}
		for _, request := range requests {
			if err := wsjson.Write(r.Context(), conn, request); err != nil {
				return
			}
			if request.ID == strings.Repeat("c", 32) {
				<-started
				_ = wsjson.Write(r.Context(), conn, Frame{Type: "cancel", ID: request.ID})
			}
			var result Frame
			if err := wsjson.Read(r.Context(), conn, &result); err != nil {
				return
			}
			resultCh <- result
		}
	}))
	defer server.Close()

	runner, err := NewRunner(Config{
		ServerURL: server.URL, StateDir: stateDir,
		Heartbeat: time.Minute, AgentVersion: "test", RuntimeVersion: "test-runtime",
		Release: func() ReleaseReport {
			return ReleaseReport{
				DesktopVersion: "2.0.0-rc.1",
				BuildInfo:      map[string]string{"core_build": "1490", "core_revision": strings.Repeat("c", 40)},
			}
		},
	}, identity, registry)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	runErr := runner.ConnectOnce(ctx)
	if runErr == nil {
		t.Fatal("expected normal test WebSocket closure")
	}
	heartbeat := <-heartbeatCh
	if heartbeat.AgentVersion != "test" || heartbeat.RuntimeVersion != "test-runtime" ||
		heartbeat.DesktopVersion != "2.0.0-rc.1" || heartbeat.BuildInfo["core_build"] != "1490" ||
		heartbeat.BuildInfo["core_revision"] != strings.Repeat("c", 40) {
		t.Fatalf("heartbeat release report = %+v", heartbeat)
	}
	close(resultCh)
	results := make(map[string]Frame)
	for result := range resultCh {
		results[result.ID] = result
	}
	catalog := results[strings.Repeat("a", 32)]
	if catalog.Response == nil || catalog.Response["tools"] == nil {
		t.Fatalf("catalog response missing: %+v", catalog)
	}
	wrong := results[strings.Repeat("b", 32)]
	if wrong.Response["isError"] != true {
		t.Fatalf("wrong-device request was not denied: %+v", wrong)
	}
	cancelled := results[strings.Repeat("c", 32)]
	if cancelled.Response["isError"] != true {
		t.Fatalf("cancelled request did not return an error result: %+v", cancelled)
	}
}

func TestReconnectBackoffResetsAfterEstablishedSession(t *testing.T) {
	if got := reconnectBackoffAfterSession(30*time.Second, true); got != time.Second {
		t.Fatalf("established session did not reset backoff: %s", got)
	}
	if got := reconnectBackoffAfterSession(8*time.Second, false); got != 8*time.Second {
		t.Fatalf("failed dial unexpectedly reset backoff: %s", got)
	}
}

func TestRemoteRequestConcurrencyIsBounded(t *testing.T) {
	stateDir := t.TempDir()
	identity, err := LoadOrCreateIdentity(stateDir, true)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	var mu sync.Mutex
	active, maxActive := 0, 0
	if err := registry.Register("read_file", func(ctx context.Context, args map[string]any) (any, error) {
		mu.Lock()
		active++
		if active > maxActive {
			maxActive = active
		}
		mu.Unlock()
		select {
		case <-release:
		case <-ctx.Done():
		}
		mu.Lock()
		active--
		mu.Unlock()
		return map[string]any{"content": []any{map[string]any{"type": "text", "text": "ok"}}}, nil
	}); err != nil {
		t.Fatal(err)
	}

	publicRaw, _ := base64.RawURLEncoding.DecodeString(identity.PublicKey)
	busyCount := make(chan int, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		message := strings.Join([]string{
			"DOTB-V3-CONNECT", r.Header.Get("X-DOTB-Device"),
			r.Header.Get("X-DOTB-Timestamp"), r.Header.Get("X-DOTB-Nonce"),
		}, string([]byte{10}))
		signature, _ := base64.RawURLEncoding.DecodeString(r.Header.Get("X-DOTB-Signature"))
		if !ed25519.Verify(ed25519.PublicKey(publicRaw), []byte(message), signature) {
			http.Error(w, "invalid proof", http.StatusUnauthorized)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "test complete")
		var heartbeat Frame
		if err := wsjson.Read(r.Context(), conn, &heartbeat); err != nil {
			return
		}
		const total = maxConcurrentRemoteRequests * 2
		for i := 0; i < total; i++ {
			id := fmt.Sprintf("%032x", i+1)
			if err := wsjson.Write(r.Context(), conn, Frame{
				Type: "request", ID: id, Method: "POST", Endpoint: "call",
				BoundDevice: identity.DeviceID,
				Payload:     map[string]any{"name": "read_file", "arguments": map[string]any{}},
			}); err != nil {
				return
			}
		}
		busy := 0
		for i := 0; i < maxConcurrentRemoteRequests; i++ {
			var result Frame
			if err := wsjson.Read(r.Context(), conn, &result); err != nil {
				return
			}
			if sc, _ := result.Response["structuredContent"].(map[string]any); sc != nil && sc["code"] == "AGENT_BUSY" {
				busy++
			}
		}
		close(release)
		for i := maxConcurrentRemoteRequests; i < total; i++ {
			var result Frame
			if err := wsjson.Read(r.Context(), conn, &result); err != nil {
				return
			}
			if sc, _ := result.Response["structuredContent"].(map[string]any); sc != nil && sc["code"] == "AGENT_BUSY" {
				busy++
			}
		}
		busyCount <- busy
	}))
	defer server.Close()

	runner, err := NewRunner(Config{
		ServerURL: server.URL, StateDir: stateDir, Heartbeat: time.Minute,
		AgentVersion: "test", RuntimeVersion: "test-runtime",
	}, identity, registry)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_ = runner.ConnectOnce(ctx)
	select {
	case busy := <-busyCount:
		if busy != maxConcurrentRemoteRequests {
			t.Fatalf("busy responses=%d want=%d", busy, maxConcurrentRemoteRequests)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	mu.Lock()
	observed := maxActive
	mu.Unlock()
	if observed > maxConcurrentRemoteRequests {
		t.Fatalf("remote concurrency exceeded bound: %d > %d", observed, maxConcurrentRemoteRequests)
	}
}

func TestResultWriteTimeoutStartsAfterSerializedWriterIsAvailable(t *testing.T) {
	received := make(chan Frame, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "test complete")
		var frame Frame
		if err := wsjson.Read(r.Context(), conn, &frame); err == nil {
			received <- frame
		}
	}))
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
	conn, _, err := websocket.Dial(t.Context(), wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "test complete")

	s := &session{conn: conn}
	s.write.Lock()
	done := make(chan error, 1)
	kind, message, err := encodeFrame(Frame{
		Type: "result", ID: strings.Repeat("a", 32),
		Response: map[string]any{"content": []any{map[string]any{"type": "text", "text": "PASS"}}},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	go func() { done <- s.writeWithTimeout(t.Context(), 25*time.Millisecond, kind, message) }()

	// Queue longer than the actual write budget. The timeout must not start
	// until the shared writer becomes available.
	time.Sleep(75 * time.Millisecond)
	s.write.Unlock()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("queued result consumed its write budget before acquiring the writer: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("queued result did not complete")
	}
	select {
	case frame := <-received:
		if frame.Type != "result" || frame.ID != strings.Repeat("a", 32) {
			t.Fatalf("unexpected frame: %+v", frame)
		}
	case <-time.After(time.Second):
		t.Fatal("server did not receive queued result")
	}
}

func TestLegacyMigrationForServerDropsForeignPairingButPreservesIdentity(t *testing.T) {
	source := t.TempDir()
	identity, err := LoadOrCreateIdentity(source, true)
	if err != nil {
		t.Fatal(err)
	}
	if err = SavePairing(source, Pairing{
		Server: "https://mcp.dotb.cloud", DeviceID: identity.DeviceID, RequestID: "legacy-request", // public-release:allow-legacy-host
	}); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "dotway")
	migration, err := MigrateLegacyStateForServer(target, source, "https://mcp-uat.trydotway.com")
	if err != nil {
		t.Fatal(err)
	}
	if !migration.Migrated || len(migration.Files) != 1 || migration.Files[0] != "identity.pem" {
		t.Fatalf("unexpected migration result: %+v", migration)
	}
	migrated, err := LoadOrCreateIdentity(target, false)
	if err != nil {
		t.Fatal(err)
	}
	if migrated.DeviceID != identity.DeviceID {
		t.Fatal("gateway-aware migration changed the legacy device identity")
	}
	if _, err = LoadPairing(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("foreign pairing should not migrate: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(target, "migration.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "different_gateway") || !strings.Contains(string(raw), "mcp-uat.trydotway.com") {
		t.Fatalf("migration evidence missing foreign pairing decision: %s", raw)
	}
}

func TestLegacyMigrationForServerKeepsMatchingPairing(t *testing.T) {
	source := t.TempDir()
	identity, err := LoadOrCreateIdentity(source, true)
	if err != nil {
		t.Fatal(err)
	}
	pair := Pairing{Server: "https://mcp-uat.trydotway.com", DeviceID: identity.DeviceID, RequestID: "uat-request"}
	if err = SavePairing(source, pair); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "dotway")
	migration, err := MigrateLegacyStateForServer(target, source, "https://mcp-uat.trydotway.com/")
	if err != nil {
		t.Fatal(err)
	}
	if !migration.Migrated || len(migration.Files) != 2 {
		t.Fatalf("matching pairing should migrate: %+v", migration)
	}
	got, err := LoadPairing(target)
	if err != nil {
		t.Fatal(err)
	}
	if got.Server != pair.Server || got.RequestID != pair.RequestID {
		t.Fatalf("pairing changed during matching migration: %+v", got)
	}
}

func TestClearProfileForcesFreshEnrollment(t *testing.T) {
	stateDir := t.TempDir()
	identity, err := LoadOrCreateIdentity(stateDir, true)
	if err != nil {
		t.Fatal(err)
	}
	if err = SavePairing(stateDir, Pairing{
		Server: "https://mcp-uat.trydotway.com", DeviceID: identity.DeviceID, RequestID: "request-before-logout",
	}); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(stateDir, "background-ready.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = ClearProfile(stateDir); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"identity.pem", "pairing.json", "background-ready.json"} {
		if _, err = os.Stat(filepath.Join(stateDir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s survived logout: %v", name, err)
		}
	}
	lifecycle, err := ReadLifecycle(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if lifecycle.State != "logged_out" || lifecycle.Details["reason"] != "explicit_logout" {
		t.Fatalf("unexpected logout lifecycle: %+v", lifecycle)
	}
	if _, err = LoadOrCreateIdentity(stateDir, false); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("logout did not require a new enrollment identity: %v", err)
	}
	fresh, err := LoadOrCreateIdentity(stateDir, true)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.DeviceID == identity.DeviceID {
		t.Fatal("fresh enrollment reused the logged-out device identity")
	}
}

func TestConnectionIntentPersistsExplicitStop(t *testing.T) {
	stateDir := t.TempDir()
	wanted, err := ConnectionWanted(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if !wanted {
		t.Fatal("legacy state without an intent should default to connected")
	}
	if err = WriteConnectionIntent(stateDir, "stopped"); err != nil {
		t.Fatal(err)
	}
	wanted, err = ConnectionWanted(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if wanted {
		t.Fatal("explicit stop intent was not persisted")
	}
	intent, err := ReadConnectionIntent(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if intent.Schema != 1 || intent.Desired != "stopped" || intent.UpdatedAt.IsZero() {
		t.Fatalf("unexpected stopped intent: %+v", intent)
	}
	if err = WriteConnectionIntent(stateDir, "connected"); err != nil {
		t.Fatal(err)
	}
	wanted, err = ConnectionWanted(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if !wanted {
		t.Fatal("explicit connect did not replace stopped intent")
	}
}

func TestConnectionIntentRejectsInvalidState(t *testing.T) {
	if err := WriteConnectionIntent(t.TempDir(), "maybe"); err == nil {
		t.Fatal("invalid connection intent accepted")
	}
}

func TestEnsureApprovedRecoversMissingGatewayPairingWithoutReenroll(t *testing.T) {
	stateDir := t.TempDir()
	identity, err := LoadOrCreateIdentity(stateDir, true)
	if err != nil {
		t.Fatal(err)
	}
	var statusCalls, recoverCalls, beginCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/enrollment/status":
			statusCalls++
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
		case "/api/v3/enrollment/recover":
			recoverCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_id": identity.DeviceID, "request_id": "recovered-request", "status": "approved",
				"auth_context":       "ctx-0123456789abcdef0123456789abcdef",
				"owner_binding":      "own-0123456789abcdef0123456789abcdef",
				"enrollment_binding": "enr-0123456789abcdef0123456789abcdef",
			})
		case "/api/v3/enrollment/begin":
			beginCalls++
			http.Error(w, "unexpected begin", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	if err := SavePairing(stateDir, Pairing{
		Server: server.URL, DeviceID: identity.DeviceID, RequestID: "stale-request",
		Expires: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(Config{ServerURL: server.URL, StateDir: stateDir}, identity)
	if err != nil {
		t.Fatal(err)
	}
	pairing, pending, err := client.EnsureApproved(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	if pending != nil || pairing.RequestID != "recovered-request" {
		t.Fatalf("unexpected recovery result pairing=%+v pending=%+v", pairing, pending)
	}
	if statusCalls != 1 || recoverCalls != 1 || beginCalls != 0 {
		t.Fatalf("unexpected calls status=%d recover=%d begin=%d", statusCalls, recoverCalls, beginCalls)
	}
	saved, err := LoadPairing(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if saved.RequestID != "recovered-request" || saved.DeviceID != identity.DeviceID {
		t.Fatalf("recovered pairing was not persisted: %+v", saved)
	}
}

func TestEnsureApprovedMissingGatewayPairingFailsClosedWhenDeviceNotApproved(t *testing.T) {
	stateDir := t.TempDir()
	identity, err := LoadOrCreateIdentity(stateDir, true)
	if err != nil {
		t.Fatal(err)
	}
	var beginCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/enrollment/status":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
		case "/api/v3/enrollment/recover":
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not approved"})
		case "/api/v3/enrollment/begin":
			beginCalls++
			http.Error(w, "unexpected begin", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	if err := SavePairing(stateDir, Pairing{
		Server: server.URL, DeviceID: identity.DeviceID, RequestID: "stale-request",
		Expires: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(Config{ServerURL: server.URL, StateDir: stateDir}, identity)
	if err != nil {
		t.Fatal(err)
	}
	_, pending, err := client.EnsureApproved(t.Context(), false)
	if !errors.Is(err, ErrApprovalRequired) {
		t.Fatalf("expected approval-required fail-closed result, got pending=%+v err=%v", pending, err)
	}
	if pending != nil || beginCalls != 0 {
		t.Fatalf("background recovery unexpectedly began enrollment: pending=%+v begin=%d", pending, beginCalls)
	}
}

func TestEnsureApprovedForbiddenNotEnrolledRecoversInteractively(t *testing.T) {
	stateDir := t.TempDir()
	identity, err := LoadOrCreateIdentity(stateDir, true)
	if err != nil {
		t.Fatal(err)
	}
	var beginCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/enrollment/status":
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not_enrolled"})
		case "/api/v3/enrollment/begin":
			beginCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"request_id":   "fresh-request",
				"expires":      time.Now().Add(time.Minute).UTC().Format(time.RFC3339),
				"code":         "abc123def456",
				"auth_context": "ctx-0123456789abcdef0123456789abcdef", // gitleaks:allow
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	if err := SavePairing(stateDir, Pairing{
		Server: server.URL, DeviceID: identity.DeviceID, RequestID: "stale-request",
		Expires: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(Config{ServerURL: server.URL, StateDir: stateDir}, identity)
	if err != nil {
		t.Fatal(err)
	}

	if _, pending, err := client.EnsureApproved(t.Context(), false); !errors.Is(err, ErrApprovalRequired) || pending != nil {
		t.Fatalf("background stale-pairing recovery did not fail closed: pending=%+v err=%v", pending, err)
	}
	if beginCalls != 0 {
		t.Fatalf("background recovery unexpectedly began enrollment: %d", beginCalls)
	}

	pairing, pending, err := client.EnsureApproved(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	if pending == nil || pending.Code != "abc123def456" || pairing.DeviceID != identity.DeviceID || beginCalls != 1 {
		t.Fatalf("interactive stale-pairing recovery failed: pairing=%+v pending=%+v begin=%d", pairing, pending, beginCalls)
	}
}

func TestEnsureApprovedExpiredPairingBeginsFreshEnrollmentWhenRecoverySaysNotEnrolled(t *testing.T) {
	stateDir := t.TempDir()
	identity, err := LoadOrCreateIdentity(stateDir, true)
	if err != nil {
		t.Fatal(err)
	}
	var recoverCalls, beginCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/enrollment/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"request_id": "stale-request", "status": "expired",
			})
		case "/api/v3/enrollment/recover":
			recoverCalls++
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not approved"})
		case "/api/v3/enrollment/begin":
			beginCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"request_id":   "fresh-after-expired",
				"expires":      time.Now().Add(time.Minute).UTC().Format(time.RFC3339),
				"code":         "fed654cba321",
				"auth_context": "ctx-fedcba9876543210fedcba9876543210", // gitleaks:allow
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	if err := SavePairing(stateDir, Pairing{
		Server: server.URL, DeviceID: identity.DeviceID, RequestID: "stale-request",
		Expires: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(Config{ServerURL: server.URL, StateDir: stateDir}, identity)
	if err != nil {
		t.Fatal(err)
	}

	if _, pending, err := client.EnsureApproved(t.Context(), false); !errors.Is(err, ErrApprovalRequired) || pending != nil {
		t.Fatalf("background expired recovery did not fail closed: pending=%+v err=%v", pending, err)
	}
	if recoverCalls != 1 || beginCalls != 0 {
		t.Fatalf("background expired recovery calls recover=%d begin=%d", recoverCalls, beginCalls)
	}

	pairing, pending, err := client.EnsureApproved(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	if pending == nil || pending.Code != "fed654cba321" || pairing.DeviceID != identity.DeviceID || recoverCalls != 2 || beginCalls != 1 {
		t.Fatalf("interactive expired recovery failed: pairing=%+v pending=%+v recover=%d begin=%d", pairing, pending, recoverCalls, beginCalls)
	}
}

func TestCapabilityProtocol014FallsBackTo0131(t *testing.T) {
	stateDir := t.TempDir()
	identity, err := LoadOrCreateIdentity(stateDir, true)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.Register("read_file", func(context.Context, map[string]any) (any, error) {
		return map[string]any{"content": []any{map[string]any{"type": "text", "text": "ok"}}}, nil
	}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var protocols, nonces []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		protocol := r.Header.Get("X-DOTB-Capability-Protocol")
		nonce := r.Header.Get("X-DOTB-Nonce")
		mu.Lock()
		protocols = append(protocols, protocol)
		nonces = append(nonces, nonce)
		mu.Unlock()
		if protocol == CapabilityProtocol {
			w.WriteHeader(http.StatusUpgradeRequired)
			_, _ = w.Write([]byte(`{"error":"legacy gateway"}`))
			return
		}
		if protocol != LegacyCapabilityProtocol {
			http.Error(w, "unexpected protocol", http.StatusBadRequest)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "test complete")
		var heartbeat Frame
		if err := wsjson.Read(r.Context(), conn, &heartbeat); err != nil {
			return
		}
		if heartbeat.ProtocolVersion != LegacyCapabilityProtocol {
			t.Errorf("fallback heartbeat protocol=%q want %q", heartbeat.ProtocolVersion, LegacyCapabilityProtocol)
		}
	}))
	defer server.Close()

	runner, err := NewRunner(Config{
		ServerURL: server.URL, StateDir: stateDir, Heartbeat: time.Minute,
		AgentVersion: "test", RuntimeVersion: "test-runtime",
	}, identity, registry)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_ = runner.ConnectOnce(ctx)

	mu.Lock()
	defer mu.Unlock()
	if len(protocols) != 2 || protocols[0] != CapabilityProtocol || protocols[1] != LegacyCapabilityProtocol {
		t.Fatalf("protocol attempts=%v", protocols)
	}
	if len(nonces) != 2 || nonces[0] == "" || nonces[1] == "" || nonces[0] == nonces[1] {
		t.Fatalf("fallback reused signed nonce: %v", nonces)
	}
}

func TestT009TransportWaitsForGatewayRouteReadyAck(t *testing.T) {
	stateDir := t.TempDir()
	identity, err := LoadOrCreateIdentity(stateDir, true)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if err = registry.Register("read_file", func(context.Context, map[string]any) (any, error) {
		return map[string]any{"content": []any{}}, nil
	}); err != nil {
		t.Fatal(err)
	}

	heartbeatCh := make(chan Frame, 1)
	sendRouteReady := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attemptID := r.Header.Get("X-DOTB-Connection-Attempt")
		if len(attemptID) != 32 {
			t.Errorf("connection attempt correlation=%q", attemptID)
		}
		w.Header().Set("X-DOTB-Gateway-Features", RouteReadyFeature)
		conn, acceptErr := websocket.Accept(w, r, nil)
		if acceptErr != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "fixture complete")
		var heartbeat Frame
		if readErr := wsjson.Read(r.Context(), conn, &heartbeat); readErr != nil {
			return
		}
		if heartbeat.CorrelationID != attemptID {
			t.Errorf("heartbeat correlation=%q want %q", heartbeat.CorrelationID, attemptID)
		}
		heartbeatCh <- heartbeat
		<-sendRouteReady
		_ = wsjson.Write(r.Context(), conn, Frame{Type: "route_ready", Stage: "ready", CorrelationID: attemptID})
		// Keep reading as the Gateway does. A peer that never reads leaves the
		// closing Agent waiting for the end of the close handshake.
		_, _, _ = conn.Read(r.Context())
	}))
	defer server.Close()

	runner, err := NewRunner(Config{
		ServerURL: server.URL, StateDir: stateDir, Heartbeat: time.Minute,
		AgentVersion: "test", RuntimeVersion: "test-runtime",
	}, identity, registry)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runner.ConnectOnce(ctx) }()

	select {
	case heartbeat := <-heartbeatCh:
		if heartbeat.Stage != "initializing_tools" {
			t.Fatalf("first heartbeat stage=%q, want initializing_tools before routed tools proof", heartbeat.Stage)
		}
	case <-time.After(time.Second):
		t.Fatal("Agent did not authenticate and send its first heartbeat")
	}
	lifecycle, err := ReadLifecycle(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if lifecycle.State != "initializing_tools" {
		t.Fatalf("lifecycle=%q before route ACK, want initializing_tools", lifecycle.State)
	}

	close(sendRouteReady)
	deadline := time.Now().Add(time.Second)
	for {
		lifecycle, err = ReadLifecycle(stateDir)
		if err == nil && lifecycle.State == "ready" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("lifecycle did not become ready after route ACK: state=%q err=%v", lifecycle.State, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Agent fixture did not stop")
	}
}

func TestT009LegacyGatewayWithoutRouteAckKeepsCompatibleReady(t *testing.T) {
	stateDir := t.TempDir()
	identity, err := LoadOrCreateIdentity(stateDir, true)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if err = registry.Register("read_file", func(context.Context, map[string]any) (any, error) {
		return map[string]any{"content": []any{}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	heartbeatCh := make(chan Frame, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("X-DOTB-Features"), RouteReadyFeature) {
			t.Error("new Agent did not advertise route_ready_v1")
		}
		conn, acceptErr := websocket.Accept(w, r, nil)
		if acceptErr != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "legacy fixture complete")
		var heartbeat Frame
		if readErr := wsjson.Read(r.Context(), conn, &heartbeat); readErr == nil {
			heartbeatCh <- heartbeat
		}
	}))
	defer server.Close()

	runner, err := NewRunner(Config{
		ServerURL: server.URL, StateDir: stateDir, Heartbeat: time.Minute,
		AgentVersion: "test", RuntimeVersion: "test-runtime",
	}, identity, registry)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runner.ConnectOnce(ctx) }()
	select {
	case heartbeat := <-heartbeatCh:
		if heartbeat.Stage != "ready" {
			t.Fatalf("legacy Gateway first heartbeat=%q, want ready compatibility mode", heartbeat.Stage)
		}
	case <-time.After(time.Second):
		t.Fatal("legacy Gateway fixture did not receive heartbeat")
	}
	lifecycle, err := ReadLifecycle(stateDir)
	if err != nil || lifecycle.State != "ready" {
		t.Fatalf("legacy Gateway lifecycle=%q err=%v, want ready", lifecycle.State, err)
	}
	cancel()
	<-done
}
