package remote

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// A Gateway that reads, and so answers pings, until quiet is closed. Then it
// keeps the connection open and says nothing, like a line that died.
func newQuietGateway(t *testing.T, quiet <-chan struct{}) *fakeGateway {
	g := &fakeGateway{nonces: make(chan string, 8)}
	release := make(chan struct{})
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.calls.Add(1)
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		reading, stop := context.WithCancel(r.Context())
		defer stop()
		go func() {
			for {
				var frame Frame
				if wsjson.Read(context.WithoutCancel(reading), conn, &frame) != nil {
					return
				}
				select {
				case <-quiet:
					<-release // no more reads, no more pongs
					return
				default:
				}
			}
		}()
		<-release
	}))
	t.Cleanup(func() { close(release); g.Close() })
	return g
}

func runLiveness(t *testing.T, g *fakeGateway, limit time.Duration, prepare func(*Runner)) (time.Duration, error) {
	t.Helper()
	r := newDirectRunner(t, g, "")
	r.config.Heartbeat = time.Second
	r.liveness = 60 * time.Millisecond
	if prepare != nil {
		prepare(r)
	}
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	started := time.Now()
	_, err := r.connectOnceState(ctx)
	return time.Since(started), err
}

func TestSilentGatewayEndsTheSession(t *testing.T) {
	quiet := make(chan struct{})
	g := newQuietGateway(t, quiet)
	time.AfterFunc(400*time.Millisecond, func() { close(quiet) })
	took, err := runLiveness(t, g, 10*time.Second, nil)
	if !errors.Is(err, errGatewaySilent) {
		t.Fatalf("after %v: %v", took, err)
	}
	if AuthenticationFailure(err) {
		t.Fatal("a silent Gateway must never look like a revoked device")
	}
}

func TestAnsweringGatewayKeepsTheSession(t *testing.T) {
	g := newQuietGateway(t, make(chan struct{}))
	if took, err := runLiveness(t, g, 1500*time.Millisecond, nil); !errors.Is(err, context.DeadlineExceeded) || took < 1400*time.Millisecond {
		t.Fatalf("the session ended after %v: %v", took, err)
	}
}

func TestWayWithoutPongsIsNotJudged(t *testing.T) {
	quiet := make(chan struct{})
	close(quiet) // stops reading after the first heartbeat
	g := newQuietGateway(t, quiet)
	if took, err := runLiveness(t, g, 1500*time.Millisecond, func(r *Runner) { r.liveness = 100 * time.Millisecond }); errors.Is(err, errGatewaySilent) {
		t.Fatalf("judged after %v although it never answered", took)
	}
}

func TestBusySessionIsNotAsked(t *testing.T) {
	s := &session{jobs: map[string]context.CancelFunc{}}
	if s.busy(time.Second) {
		t.Fatal("a new session is busy")
	}
	s.track("a", func() {})
	if !s.busy(time.Second) {
		t.Fatal("a running request does not count")
	}
	s.untrack("a")
	s.lastResult.Store(time.Now().UnixNano())
	if !s.busy(time.Second) || s.busy(0) {
		t.Fatal("a result on its way does not count")
	}
}
