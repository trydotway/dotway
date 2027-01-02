package onlineupdate

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dotway.dev/agent/internal/cliruntime"
	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/remote"
	"dotway.dev/agent/internal/updateflow"
)

var sum = "sha512-" + base64.StdEncoding.EncodeToString(make([]byte, 64))

func offerOf(version string) remote.UpdateOffer {
	return remote.UpdateOffer{Version: version, Integrity: sum, PlatformIntegrity: sum}
}

func id(c string) string { return strings.Repeat(c, 32) }

type badge struct {
	stop     chan struct{}
	once     sync.Once
	closed   atomic.Bool
	lost     atomic.Bool
	question *computer.PromptDecision
}

func (b *badge) Stopped() <-chan struct{}             { return b.stop }
func (b *badge) Close() error                         { b.closed.Store(true); return nil }
func (b *badge) CollapsePrompt(context.Context) error { return nil }
func (b *badge) Failed() bool                         { return b.lost.Load() }
func (b *badge) press()                               { b.once.Do(func() { close(b.stop) }) }

type desk struct {
	*Manager
	shown    chan *badge
	launched chan updateflow.Record
	idleFor  atomic.Int64
	runs     atomic.Int32
	refuse   atomic.Bool
}

func newDesk(t *testing.T) *desk {
	d := &desk{shown: make(chan *badge, 8), launched: make(chan updateflow.Record, 8)}
	d.Manager = newManager(cliruntime.Store{Home: t.TempDir()}, "pc1", "https://gateway.test", "2.0.0-rc.32", t.Logf)
	d.idleFor.Store(int64(time.Hour))
	d.times = timing{watch: 5 * time.Millisecond, rest: 10 * time.Millisecond, settle: time.Millisecond, quiet: 10 * time.Second, look: 5 * time.Millisecond,
		question: 2 * time.Second, later: time.Hour, ignored: 30 * time.Minute, retry: 20 * time.Millisecond, news: 20 * time.Millisecond}
	d.launch = func(r updateflow.Record) error { d.launched <- r; return nil }
	d.running = func() int { return int(d.runs.Load()) }
	d.idle = func() time.Duration { return time.Duration(d.idleFor.Load()) }
	d.ask = func(_ context.Context, _ string, _ *atomic.Bool, p *computer.PromptDecision) (computer.OwnQuestion, error) {
		if d.refuse.Load() {
			return nil, computer.ErrUnavailable
		}
		b := &badge{stop: make(chan struct{}), question: p}
		d.shown <- b
		return b, nil
	}
	return d
}

func (d *desk) start(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); d.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
}

func (d *desk) next(t *testing.T) *badge {
	t.Helper()
	select {
	case b := <-d.shown:
		return b
	case <-time.After(3 * time.Second):
		t.Fatal("no badge")
		return nil
	}
}

func (d *desk) none(t *testing.T) {
	t.Helper()
	select {
	case b := <-d.shown:
		t.Fatal("a badge: " + b.question.Prompt().Question)
	case r := <-d.launched:
		t.Fatal("an update", r)
	case <-time.After(80 * time.Millisecond):
	}
}

func TestBadgeInstalls(t *testing.T) {
	d := newDesk(t)
	d.start(t)
	d.Offer(offerOf("2.0.0-rc.33"))
	d.none(t) // not before the computer is connected
	vietnamese := new(atomic.Bool)
	vietnamese.Store(true)
	d.Connected(vietnamese)
	b := d.next(t)
	if p := b.question.Prompt(); p.Question != "Có bản Dotway 2.0.0-rc.33" || p.Options[0].Label != "Cập nhật ngay" {
		t.Fatal(p)
	}
	b.question.SelectLocal(0)
	r := <-d.launched
	if r.Source != updateflow.SourceBadge || r.Target != "2.0.0-rc.33" || r.Previous != "2.0.0-rc.32" || r.Device != "pc1" {
		t.Fatal(r)
	}
	d.none(t)
	if !b.closed.Load() {
		t.Fatal("the card stayed")
	}
}

func TestBadgeTakesNoForAnAnswer(t *testing.T) {
	for name, answer := range map[string]func(*badge){
		"not now": func(b *badge) { b.question.SelectLocal(1) },
		"closed":  func(b *badge) { b.question.DeclineLocal() },
		"stop":    func(b *badge) { b.press() },
	} {
		t.Run(name, func(t *testing.T) {
			d := newDesk(t)
			d.Connected(new(atomic.Bool))
			d.Offer(offerOf("2.0.0-rc.33"))
			d.start(t)
			answer(d.next(t))
			d.none(t)
			// The same release again, for example after a reconnect.
			d.Offer(remote.UpdateOffer{})
			d.Offer(offerOf("2.0.0-rc.33"))
			d.none(t)
			// The next release is a new question.
			d.Offer(offerOf("2.0.0-rc.34"))
			if b := d.next(t); !strings.Contains(b.question.Prompt().Question, "rc.34") {
				t.Fatal(b.question.Prompt())
			}
		})
	}
}

func TestBadgeGivesWayToAnAI(t *testing.T) {
	d := newDesk(t)
	d.idleFor.Store(0)
	d.Connected(new(atomic.Bool))
	d.Offer(offerOf("2.0.0-rc.33"))
	d.start(t)
	d.none(t)
	d.idleFor.Store(int64(time.Hour))
	first := d.next(t)
	d.idleFor.Store(0) // an AI starts to use the screen
	select {
	case <-first.question.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("the card stayed above the work")
	}
	d.none(t)
	d.idleFor.Store(int64(time.Hour))
	d.next(t) // and comes back, because nobody answered
}

func TestBadgeTriesAgainWithoutADesktop(t *testing.T) {
	d := newDesk(t)
	d.refuse.Store(true)
	d.Connected(new(atomic.Bool))
	d.Offer(offerOf("2.0.0-rc.33"))
	d.start(t)
	d.none(t)
	d.refuse.Store(false)
	d.next(t)
}

func TestOfferMustBeNewer(t *testing.T) {
	d := newDesk(t)
	d.Connected(new(atomic.Bool))
	d.start(t)
	for _, o := range []remote.UpdateOffer{offerOf("2.0.0-rc.32"), offerOf("2.0.0-rc.1"), {Version: "2.0.0-rc.33"}, {Version: "2.0.0-rc.33", Integrity: sum}} {
		d.Offer(o)
		d.none(t)
	}
}

func request(c string) remote.UpdateRequest {
	return remote.UpdateRequest{ID: id(c), UpdateOffer: offerOf("2.0.0-rc.33"), Source: updateflow.SourcePortal}
}

func TestPortalNeedsNoBadge(t *testing.T) {
	d := newDesk(t)
	d.runs.Store(2)
	var refusal *remote.UpdateRefusal
	if _, err := d.Start(t.Context(), request("a")); !errors.As(err, &refusal) || refusal.Code != "UPDATE_DEVICE_BUSY" || refusal.Running != 2 {
		t.Fatal(err)
	}
	in := request("a")
	in.Interrupt = true
	state, err := d.Start(t.Context(), in)
	if err != nil || state.State != updateflow.StateAccepted || state.To != "2.0.0-rc.33" || (<-d.launched).Source != updateflow.SourcePortal {
		t.Fatal(state, err)
	}
	// A repeated request is answered although the commands still run.
	if again, err := d.Start(t.Context(), request("a")); err != nil || again.ID != state.ID {
		t.Fatal(again, err)
	}
	in = request("b")
	in.Interrupt = true
	if running, err := d.Start(t.Context(), in); !errors.As(err, &refusal) || refusal.Code != "UPDATE_RUNNING" || running.ID != state.ID {
		t.Fatal(running, err)
	}
	d.none(t)
}

func TestCommandOfAnAI(t *testing.T) {
	d := newDesk(t)
	d.runs.Store(1) // the command itself
	d.start(t)
	if err := updateflow.WriteRequest(d.store, updateflow.Request{ID: id("a"), Version: "2.0.0-rc.33", Integrity: sum, PlatformIntegrity: sum}); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-d.launched:
		if r.ID != id("a") || r.Source != updateflow.SourceChat {
			t.Fatal(r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the request was not taken")
	}
	d.none(t)
}

func TestFollowTellsEachStateOnce(t *testing.T) {
	d := newDesk(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	told := make(chan string, 16)
	go func() {
		_ = d.Follow(ctx, func(s remote.UpdateState) error { told <- s.State; return nil })
	}()
	in := request("a")
	if _, err := d.Start(ctx, in); err != nil {
		t.Fatal(err)
	}
	r := <-d.launched
	want := []string{updateflow.StateAccepted, updateflow.StateDownloading, updateflow.StateSucceeded}
	for i, state := range want {
		if i > 0 {
			r.State = state
			if _, err := updateflow.Save(d.store, r); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case got := <-told:
			if got != state {
				t.Fatal(got, state)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("nothing told for " + state)
		}
	}
	select {
	case again := <-told:
		t.Fatal("told again: " + again)
	case <-time.After(50 * time.Millisecond):
	}
	// The Agent that comes back after the restart tells the end of it.
	next, stop := context.WithCancel(t.Context())
	defer stop()
	back := newManager(d.store, "pc1", "https://gateway.test", "2.0.0-rc.33", t.Logf)
	back.times = d.times
	_ = back.Follow(next, func(s remote.UpdateState) error { told <- s.State; stop(); return nil })
	if got := <-told; got != updateflow.StateSucceeded {
		t.Fatal(got)
	}
}

func TestBadgeTellsHowItWent(t *testing.T) {
	for state, want := range map[string]string{updateflow.StateSucceeded: "Updated to 2.0.0-rc.33", updateflow.StateRolledBack: "The update did not work"} {
		d := newDesk(t)
		r, err := updateflow.Create(d.store, updateflow.Record{ID: id("a"), Device: "pc1", Gateway: "https://gateway.test", Source: updateflow.SourceBadge,
			Previous: "2.0.0-rc.32", Target: "2.0.0-rc.33", State: state})
		if err != nil {
			t.Fatal(r, err)
		}
		d.Connected(new(atomic.Bool))
		d.start(t)
		if got := d.next(t).question.Prompt(); got.Question != want || len(got.Options) != 0 {
			t.Fatal(got)
		}
	}
}

// The words have to fit the badge in both languages.
func TestCardsFit(t *testing.T) {
	for _, vietnamese := range []bool{false, true} {
		language := new(atomic.Bool)
		language.Store(vietnamese)
		for _, running := range []int{0, 12} {
			if err := computer.CheckQuestion(updateCard("2.10.10-rc.100", running, language)); err != nil {
				t.Errorf("vietnamese=%v running=%d: %v", vietnamese, running, err)
			}
		}
	}
}
