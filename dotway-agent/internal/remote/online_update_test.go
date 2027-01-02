package remote

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dotway.dev/agent/internal/engine"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type fakeUpdates struct {
	offers  chan UpdateOffer
	started chan UpdateRequest
	answer  error
}

func (f *fakeUpdates) Command() (string, string) { return "/home/a/dotway-agent", "bash" }
func (f *fakeUpdates) Offer(o UpdateOffer)       { f.offers <- o }
func (f *fakeUpdates) Start(_ context.Context, r UpdateRequest) (UpdateState, error) {
	f.started <- r
	return UpdateState{ID: r.ID, To: r.Version, State: "accepted", Source: r.Source}, f.answer
}
func (f *fakeUpdates) Follow(ctx context.Context, send func(UpdateState) error) error {
	if err := send(UpdateState{ID: "x", State: "succeeded"}); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}

// dialog connects an Agent to a Gateway that says what talk makes it say.
func dialog(t *testing.T, updates Updates, features string, talk func(ctx context.Context, header http.Header, conn *websocket.Conn)) {
	t.Helper()
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-DOTB-Gateway-Features", features)
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		defer close(done)
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		talk(ctx, r.Header, conn)
	}))
	defer server.Close()
	dir := t.TempDir()
	identity, err := LoadOrCreateIdentity(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	runner, err := NewRunner(Config{ServerURL: server.URL, StateDir: dir, AgentVersion: "2.0.0-rc.32", RuntimeVersion: "test", Updates: updates}, identity, registry)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	// The last lifecycle write can finish after the server handler returns.
	// Stop the runner before TempDir removes its state.
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_, _ = runner.connectOnceState(ctx)
	}()
	defer func() {
		cancel()
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Error("Agent still running at the end of the dialog")
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("no dialog")
	}
}

func readUntil(t *testing.T, ctx context.Context, conn *websocket.Conn, kind string) Frame {
	for {
		var frame Frame
		if err := wsjson.Read(ctx, conn, &frame); err != nil {
			t.Errorf("waiting for %s: %v", kind, err)
			return Frame{}
		}
		if frame.Type == kind {
			return frame
		}
	}
}

func TestOnlineUpdateOverTheConnection(t *testing.T) {
	updates := &fakeUpdates{offers: make(chan UpdateOffer, 1), started: make(chan UpdateRequest, 4)}
	dialog(t, updates, OnlineUpdateFeature, func(ctx context.Context, header http.Header, conn *websocket.Conn) {
		if !strings.Contains(header.Get("X-DOTB-Features"), OnlineUpdateFeature) {
			t.Error("the Agent did not say that it can update")
		}
		if ready := readUntil(t, ctx, conn, "update_ready"); ready.Payload["program"] != "/home/a/dotway-agent" || ready.Payload["shell"] != "bash" {
			t.Error(ready.Payload)
		}
		if state := readUntil(t, ctx, conn, "update_state"); state.Payload["state"] != "succeeded" {
			t.Error(state.Payload)
		}
		_ = wsjson.Write(ctx, conn, Frame{Type: "update_offer", Payload: map[string]any{"version": "2.0.0-rc.33", "integrity": "a", "platform_integrity": "b"}})
		if got := <-updates.offers; got != (UpdateOffer{"2.0.0-rc.33", "a", "b"}) {
			t.Error(got)
		}
		device := header.Get("X-DOTB-Device")
		payload := map[string]any{"update_id": strings.Repeat("a", 32), "version": "2.0.0-rc.33", "integrity": "a", "platform_integrity": "b", "source": "portal", "interrupt": true}
		ask := func(id string, grants []string, bound string) map[string]any {
			_ = wsjson.Write(ctx, conn, Frame{Type: "request", ID: strings.Repeat(id, 32), Method: "POST", Endpoint: "update", BoundDevice: bound, Grants: grants, Payload: payload})
			return readUntil(t, ctx, conn, "result").Response
		}
		code := func(response map[string]any) any {
			state, _ := response["structuredContent"].(map[string]any)
			return state["code"]
		}
		if got := code(ask("1", nil, device)); got != "OPERATION_NOT_PERMITTED" {
			t.Error("without the word of the Gateway:", got)
		}
		if got := code(ask("2", []string{GrantOnlineUpdate}, "")); got != "OPERATION_NOT_PERMITTED" {
			t.Error("for no device:", got)
		}
		if len(updates.started) != 0 {
			t.Error("an update started")
		}
		answer, _ := ask("3", []string{GrantOnlineUpdate}, device)["structuredContent"].(map[string]any)
		if got := <-updates.started; got.Version != "2.0.0-rc.33" || got.Integrity != "a" || !got.Interrupt || got.Source != "portal" || answer["state"] != "accepted" {
			t.Error(got, answer)
		}
		updates.answer = &UpdateRefusal{Code: "UPDATE_DEVICE_BUSY", Message: "busy", Running: 3}
		refused, _ := ask("4", []string{GrantOnlineUpdate}, device)["structuredContent"].(map[string]any)
		if refused["code"] != "UPDATE_DEVICE_BUSY" || refused["running"] != float64(3) {
			t.Error(refused)
		}
	})
}

// A Gateway that does not know the frames would end the connection.
func TestOlderGatewayHearsNothingOfUpdates(t *testing.T) {
	updates := &fakeUpdates{offers: make(chan UpdateOffer, 1), started: make(chan UpdateRequest, 1)}
	dialog(t, updates, "", func(ctx context.Context, _ http.Header, conn *websocket.Conn) {
		ctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		defer cancel()
		for {
			var frame Frame
			if err := wsjson.Read(ctx, conn, &frame); err != nil {
				return
			}
			if strings.HasPrefix(frame.Type, "update") {
				raw, _ := json.Marshal(frame)
				t.Errorf("%s", raw)
			}
		}
	})
}

func TestAgentOfAnAppDoesNotOfferUpdates(t *testing.T) {
	dialog(t, nil, OnlineUpdateFeature, func(_ context.Context, header http.Header, _ *websocket.Conn) {
		if strings.Contains(header.Get("X-DOTB-Features"), OnlineUpdateFeature) {
			t.Error("says that it can update")
		}
	})
}
