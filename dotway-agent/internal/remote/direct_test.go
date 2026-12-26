package remote

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"dotway.dev/agent/internal/engine"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type fakeGateway struct {
	*httptest.Server
	calls  atomic.Int32
	nonces chan string
}

// newFakeGateway accepts Agents, or refuses them with a status.
func newFakeGateway(t *testing.T, refuse int) *fakeGateway {
	g := &fakeGateway{nonces: make(chan string, 8)}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.calls.Add(1)
		g.nonces <- r.Header.Get("X-DOTB-Nonce")
		if refuse != 0 {
			http.Error(w, "refused", refuse)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		var heartbeat Frame
		_ = wsjson.Read(r.Context(), conn, &heartbeat)
		conn.Close(websocket.StatusNormalClosure, "end of the fixture")
	}))
	t.Cleanup(g.Close)
	return g
}

func newDirectRunner(t *testing.T, main *fakeGateway, direct string) *Runner {
	t.Helper()
	stateDir := t.TempDir()
	if direct != "" {
		if err := os.WriteFile(filepath.Join(stateDir, directFile), []byte(direct+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	identity, err := LoadOrCreateIdentity(stateDir, true)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewRunner(Config{ServerURL: main.URL, StateDir: stateDir, Heartbeat: time.Minute, AgentVersion: "test", RuntimeVersion: "test"}, identity, registry)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func connectOnce(t *testing.T, r *Runner) (bool, error) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	return r.connectOnceState(ctx)
}

func TestDirectWayIsTakenFirst(t *testing.T) {
	main, direct := newFakeGateway(t, 0), newFakeGateway(t, 0)
	r := newDirectRunner(t, main, direct.URL)
	if connected, _ := connectOnce(t, r); !connected || direct.calls.Load() != 1 || main.calls.Load() != 0 {
		t.Fatalf("connected=%v direct=%d main=%d", connected, direct.calls.Load(), main.calls.Load())
	}
	// The session ended at once, so the main address has its turn.
	if connected, _ := connectOnce(t, r); !connected || direct.calls.Load() != 1 || main.calls.Load() != 1 {
		t.Fatalf("connected=%v direct=%d main=%d", connected, direct.calls.Load(), main.calls.Load())
	}
	r.directAfter = time.Now()
	if _, _ = connectOnce(t, r); direct.calls.Load() != 2 {
		t.Fatal("the direct way was not tried again after its rest")
	}
}

func TestDirectWayCannotRevokeOrStopAnAgent(t *testing.T) {
	for _, status := range []int{401, 403, 404, 426, 502, 503} {
		main, direct := newFakeGateway(t, 0), newFakeGateway(t, status)
		r := newDirectRunner(t, main, direct.URL)
		connected, err := connectOnce(t, r)
		if !connected || AuthenticationFailure(err) || direct.calls.Load() != 1 || main.calls.Load() != 1 {
			t.Errorf("%d: connected=%v err=%v direct=%d main=%d", status, connected, err, direct.calls.Load(), main.calls.Load())
		}
		if a, b := <-direct.nonces, <-main.nonces; a == "" || a == b {
			t.Errorf("%d: the same signature was used on both ways", status)
		}
	}
	gone := newFakeGateway(t, 0)
	gone.Close()
	main := newFakeGateway(t, 0)
	if connected, _ := connectOnce(t, newDirectRunner(t, main, gone.URL)); !connected || main.calls.Load() != 1 {
		t.Error("an address that does not answer kept the Agent offline")
	}
}

func TestMainAddressStillRevokes(t *testing.T) {
	main, direct := newFakeGateway(t, 403), newFakeGateway(t, 403)
	if _, err := connectOnce(t, newDirectRunner(t, main, direct.URL)); !AuthenticationFailure(err) {
		t.Fatal(err)
	}
}

func TestDirectFileMustNameAnHTTPSOrigin(t *testing.T) {
	for _, bad := range []string{"http://example.com", "https://example.com/path", "https://user@example.com", "example.com", " "} {
		main := newFakeGateway(t, 0)
		if connected, _ := connectOnce(t, newDirectRunner(t, main, bad)); !connected || main.calls.Load() != 1 {
			t.Errorf("%q", bad)
		}
	}
	main := newFakeGateway(t, 0)
	if connected, _ := connectOnce(t, newDirectRunner(t, main, "")); !connected || main.calls.Load() != 1 {
		t.Error("without the file nothing may change")
	}
}

func TestPublicGatewayHasADirectWay(t *testing.T) {
	stateDir := t.TempDir()
	check := func(server, want string) {
		t.Helper()
		if got, err := readDirectGateway(stateDir, server); err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", server, got, err, want)
		}
	}
	check(DefaultGateway, publicDirect)
	check("https://mcp-uat.trydotway.com", "") // never sent to Production
	file := filepath.Join(stateDir, directFile)
	if err := os.WriteFile(file, []byte("Off\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	check(DefaultGateway, "")
	if err := os.WriteFile(file, []byte("https://other.example\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	check(DefaultGateway, "https://other.example")
}
