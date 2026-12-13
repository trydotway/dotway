package broker

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
)

func testServer(t *testing.T, profile string) (*Server, []byte) {
	t.Helper()
	dir := t.TempDir()
	key := []byte("0123456789abcdef0123456789abcdef0123456789abcdef")
	keyFile := filepath.Join(dir, "key")
	if err := os.WriteFile(keyFile, key, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := NewServer(Config{Endpoint: filepath.Join(dir, "sock"), KeyFile: keyFile, ProfileFile: profile, MaxConcurrent: 4})
	if err != nil {
		t.Fatal(err)
	}
	return s, key
}

func signedRequest(t *testing.T, key []byte, body []byte, nonce string) *http.Request {
	t.Helper()
	ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
	req := httptest.NewRequest(http.MethodPost, "/v1/run", bytes.NewReader(body))
	req.Header.Set("X-Dotway-Ts", ts)
	req.Header.Set("X-Dotway-Nonce", nonce)
	req.Header.Set("X-Dotway-Mac", sign(key, ts, nonce, body))
	return req
}

func brokerFixtureCommand(unix, windows string) RunRequest {
	req := RunRequest{Capability: "process.run", Command: unix, Shell: "sh", TimeoutMS: 1000}
	if runtime.GOOS == "windows" {
		req.Command = windows
		req.Shell = "powershell"
		req.TimeoutMS = 15000
	}
	return req
}

func TestBrokerAuthReplayAndExecution(t *testing.T) {
	s, key := testServer(t, "")
	body, _ := json.Marshal(brokerFixtureCommand("printf broker-ok", "Write-Output broker-ok"))
	nonce := "abcdefghijklmnop123456"
	w := httptest.NewRecorder()
	s.handleRun(w, signedRequest(t, key, body, nonce))
	if w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte("broker-ok")) {
		t.Fatalf("first request: code=%d body=%s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.handleRun(w, signedRequest(t, key, body, nonce))
	if w.Code != 409 {
		t.Fatalf("replay code=%d body=%s", w.Code, w.Body.String())
	}
	bad := signedRequest(t, key, body, "abcdefghijklmnop654321")
	bad.Header.Set("X-Dotway-Mac", "bad")
	w = httptest.NewRecorder()
	s.handleRun(w, bad)
	if w.Code != 401 {
		t.Fatalf("bad mac code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestBrokerUnknownCapabilityDeniedAndAudited(t *testing.T) {
	dir := t.TempDir()
	key := []byte("0123456789abcdef0123456789abcdef0123456789abcdef")
	keyFile := filepath.Join(dir, "key")
	auditFile := filepath.Join(dir, "audit.jsonl")
	if err := os.WriteFile(keyFile, key, 0o600); err != nil {
		t.Fatal(err)
	}
	server, err := NewServer(Config{
		Endpoint: filepath.Join(dir, "sock"), KeyFile: keyFile,
		AuditFile: auditFile, MaxConcurrent: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(RunRequest{Capability: "filesystem.root", Command: "id", Shell: "sh"})
	recorder := httptest.NewRecorder()
	server.handleRun(recorder, signedRequest(t, key, body, "unknowncapability123456"))
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("unknown capability code=%d body=%s", recorder.Code, recorder.Body.String())
	}
	audit, err := os.ReadFile(auditFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(audit, []byte("capability_not_allowed")) ||
		bytes.Contains(audit, []byte("\"command\":\"id\"")) {
		t.Fatalf("unexpected audit record: %s", audit)
	}
}

func TestBrokerRestrictionDeny(t *testing.T) {
	dir := t.TempDir()
	profile := filepath.Join(dir, "profile.json")
	if err := os.WriteFile(profile, []byte(`{"version":1,"mode":"restricted","blocked_command_patterns":["blocked-probe"],"max_timeout_ms":1000}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, key := testServer(t, profile)
	req := brokerFixtureCommand("printf blocked-probe", "Write-Output blocked-probe")
	req.TimeoutMS = 500
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	s.handleRun(w, signedRequest(t, key, body, "restrictionnonce123456"))
	if w.Code != 403 {
		t.Fatalf("deny code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestRunCommandTimeout(t *testing.T) {
	start := time.Now()
	req := brokerFixtureCommand("sleep 2", "Start-Sleep -Seconds 10")
	req.TimeoutMS = 100
	result, err := runCommand(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !result.TimedOut {
		t.Fatalf("expected timeout: %+v", result)
	}
	bound := time.Second
	if runtime.GOOS == "windows" {
		bound = 5 * time.Second
	}
	if time.Since(start) > bound {
		t.Fatalf("timeout was not bounded: %s", time.Since(start))
	}
}

func TestBrokerRejectsUnsupportedShell(t *testing.T) {
	req := brokerFixtureCommand("printf marker", "Write-Output marker")
	req.Shell = "unsupported-fixture"
	if _, err := invocation(req); err == nil {
		t.Fatal("unsupported broker shell was accepted")
	}
}