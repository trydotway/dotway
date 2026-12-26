package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

type taskContextLeaseFixture struct {
	stop   chan struct{}
	mu     sync.Mutex
	titles []string
}

func newTaskContextLeaseFixture() *taskContextLeaseFixture {
	return &taskContextLeaseFixture{stop: make(chan struct{})}
}
func (l *taskContextLeaseFixture) Stopped() <-chan struct{} { return l.stop }
func (l *taskContextLeaseFixture) Close() error             { return nil }
func (l *taskContextLeaseFixture) UpdateTask(_ context.Context, title string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.titles = append(l.titles, title)
	return nil
}
func (l *taskContextLeaseFixture) lastTitle() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.titles) == 0 {
		return ""
	}
	return l.titles[len(l.titles)-1]
}

var _ computer.TaskAwareLease = (*taskContextLeaseFixture)(nil)

func TestSpec009TaskContextRevisionLeaseAndHandoff(t *testing.T) {
	reg := NewTaskContextRegistry()
	meta := engine.ExecutionMeta{Actor: "owner-a", DeviceID: "pc-test", SessionID: "session-a"}
	set := TaskContextUpdate{Actor: meta.Actor, DeviceID: meta.DeviceID, SessionID: meta.SessionID, Operation: "set", TaskID: "task-a", Revision: 1, DisplayTitle: "Updating Cloudflare DNS"}
	ack, err := reg.Apply(t.Context(), set)
	if err != nil || ack.Rendered || ack.Status != "stored" {
		t.Fatalf("pre-lease set=%+v err=%v", ack, err)
	}
	if got := reg.Title(meta); got != set.DisplayTitle {
		t.Fatalf("pre-lease title=%q", got)
	}

	lease := newTaskContextLeaseFixture()
	epoch, title := reg.Activate(t.Context(), meta, lease)
	if epoch == 0 || title != set.DisplayTitle || lease.lastTitle() != set.DisplayTitle {
		t.Fatalf("activate epoch=%d title=%q rendered=%q", epoch, title, lease.lastTitle())
	}

	update := set
	update.Operation, update.Revision, update.DisplayTitle = "update", 2, "Reviewing AWS Bedrock access"
	ack, err = reg.Apply(t.Context(), update)
	if err != nil || !ack.Rendered || ack.LeaseEpoch != epoch || lease.lastTitle() != update.DisplayTitle {
		t.Fatalf("rendered update=%+v err=%v title=%q", ack, err, lease.lastTitle())
	}

	idem, err := reg.Apply(t.Context(), update)
	if err != nil || idem.Status != "idempotent" {
		t.Fatalf("idempotent=%+v err=%v", idem, err)
	}
	stale := update
	stale.Revision = 1
	if _, err = reg.Apply(t.Context(), stale); !errors.Is(err, ErrTaskContextStale) {
		t.Fatalf("stale error=%v", err)
	}

	other := TaskContextUpdate{Actor: "owner-a", DeviceID: "pc-test", SessionID: "session-b", Operation: "set", TaskID: "task-b", Revision: 1, DisplayTitle: "Other session"}
	if _, err = reg.Apply(t.Context(), other); !errors.Is(err, ErrTaskContextLeaseFenced) {
		t.Fatalf("competing session error=%v", err)
	}

	clear := update
	clear.Operation, clear.Revision, clear.DisplayTitle = "clear", 3, ""
	ack, err = reg.Apply(t.Context(), clear)
	if err != nil || ack.Rendered || lease.lastTitle() != "" {
		t.Fatalf("clear=%+v err=%v rendered=%q", ack, err, lease.lastTitle())
	}

	reg.RetireLease(lease, "done")
	if got := reg.Title(meta); got != "" {
		t.Fatalf("retired title=%q", got)
	}
}

func TestSpec009TaskContextValidationAndPrivacyBoundary(t *testing.T) {
	base := TaskContextUpdate{Actor: "owner", DeviceID: "pc-test", SessionID: "session", Operation: "set", TaskID: "task", Revision: 1, DisplayTitle: "Editing release notes"}
	cases := []TaskContextUpdate{
		func() TaskContextUpdate { v := base; v.DisplayTitle = "line one\nline two"; return v }(),
		func() TaskContextUpdate { v := base; v.DisplayTitle = "Review \u202e spoof"; return v }(),
		func() TaskContextUpdate { v := base; v.DisplayTitle = string([]byte{0xff, 0xfe}); return v }(),
		func() TaskContextUpdate { v := base; v.DisplayTitle = strings.Repeat("x", 65); return v }(),
		func() TaskContextUpdate { v := base; v.TaskID = ""; return v }(),
		func() TaskContextUpdate { v := base; v.Revision = 0; return v }(),
	}
	for i, in := range cases {
		if _, err := normalizeTaskContextUpdate(in); !errors.Is(err, ErrTaskContextInvalid) {
			t.Fatalf("case %d error=%v", i, err)
		}
	}
	normalized, err := normalizeTaskContextUpdate(func() TaskContextUpdate { v := base; v.DisplayTitle = "  Reviewing   AWS  access  "; return v }())
	if err != nil || normalized.DisplayTitle != "Reviewing AWS access" {
		t.Fatalf("normalized=%q err=%v", normalized.DisplayTitle, err)
	}
}

func TestSpec009TaskContextRetireAllPreservesRevisionFence(t *testing.T) {
	reg := NewTaskContextRegistry()
	in := TaskContextUpdate{Actor: "owner", DeviceID: "pc-test", SessionID: "session", Operation: "set", TaskID: "task", Revision: 7, DisplayTitle: "Current task"}
	if _, err := reg.Apply(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	reg.RetireAll("disconnect")
	stale := in
	stale.Revision = 6
	if _, err := reg.Apply(t.Context(), stale); !errors.Is(err, ErrTaskContextStale) {
		t.Fatalf("retire lost revision fence: %v", err)
	}
	next := in
	next.Operation = "update"
	next.Revision = 8
	next.DisplayTitle = "Should require set after retire"
	if _, err := reg.Apply(t.Context(), next); !errors.Is(err, ErrTaskContextConflict) {
		t.Fatalf("retired update should conflict: %v", err)
	}
}

func FuzzSpec009TaskContextTitleNeverPanics(f *testing.F) {
	for _, seed := range []string{
		"Updating Cloudflare DNS",
		"Đang kiểm tra release",
		"مرحبا",
		"line one\\nline two",
		"Review \\u202e spoof",
		string([]byte{0xff, 0xfe}),
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, title string) {
		got, err := normalizeTaskTitle(title)
		if err == nil {
			if got == "" || utf8.RuneCountInString(got) > 64 {
				t.Fatalf("accepted invalid normalized title %q", got)
			}
			for _, r := range got {
				if taskTitleUnsafeRune(r) {
					t.Fatalf("accepted unsafe rune %U in %q", r, got)
				}
			}
		}
	})
}

func TestSpec009TaskContextConcurrentOrderingAndHandoffFence(t *testing.T) {
	reg := NewTaskContextRegistry()
	a := TaskContextUpdate{
		Actor: "owner", DeviceID: "pc-test", SessionID: "session-a",
		Operation: "set", TaskID: "task-a", Revision: 1, DisplayTitle: "Starting task",
	}
	if _, err := reg.Apply(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	leaseA := newTaskContextLeaseFixture()
	reg.Activate(t.Context(), engine.ExecutionMeta{Actor: a.Actor, DeviceID: a.DeviceID, SessionID: a.SessionID}, leaseA)

	const maxRevision = 32
	var wg sync.WaitGroup
	errs := make(chan error, maxRevision+1)
	for revision := uint64(2); revision <= maxRevision; revision++ {
		revision := revision
		wg.Add(1)
		go func() {
			defer wg.Done()
			update := a
			update.Operation = "update"
			update.Revision = revision
			update.DisplayTitle = "Revision " + fmt.Sprint(revision)
			_, err := reg.Apply(context.Background(), update)
			if err != nil && !errors.Is(err, ErrTaskContextStale) {
				errs <- err
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := reg.Apply(context.Background(), TaskContextUpdate{
			Actor: "owner", DeviceID: "pc-test", SessionID: "session-b",
			Operation: "set", TaskID: "task-b", Revision: 1, DisplayTitle: "Competing task",
		})
		if !errors.Is(err, ErrTaskContextLeaseFenced) {
			errs <- fmt.Errorf("competing session error=%v", err)
		}
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if got := reg.Metrics().LastRevision; got != maxRevision {
		t.Fatalf("final revision=%d want %d", got, maxRevision)
	}

	reg.RetireLease(leaseA, "handoff")
	b := TaskContextUpdate{
		Actor: "owner", DeviceID: "pc-test", SessionID: "session-b",
		Operation: "set", TaskID: "task-b", Revision: 1, DisplayTitle: "New owner task",
	}
	if _, err := reg.Apply(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	leaseB := newTaskContextLeaseFixture()
	reg.Activate(t.Context(), engine.ExecutionMeta{Actor: b.Actor, DeviceID: b.DeviceID, SessionID: b.SessionID}, leaseB)

	oldWriter := a
	oldWriter.Operation = "update"
	oldWriter.Revision = maxRevision + 100
	oldWriter.DisplayTitle = "Stale previous lease"
	if _, err := reg.Apply(t.Context(), oldWriter); !errors.Is(err, ErrTaskContextLeaseFenced) {
		t.Fatalf("prior-session writer not fenced after handoff: %v", err)
	}
}

type failingTaskAwareLease struct{ stop chan struct{} }

func (l *failingTaskAwareLease) Stopped() <-chan struct{} { return l.stop }
func (l *failingTaskAwareLease) Close() error             { return nil }
func (l *failingTaskAwareLease) UpdateTask(context.Context, string) error {
	return errors.New("synthetic renderer failure")
}

func TestSpec009TaskContextRendererFailureFallsBackWithoutAuthorizationFailure(t *testing.T) {
	reg := NewTaskContextRegistry()
	meta := engine.ExecutionMeta{Actor: "owner", DeviceID: "pc-test", SessionID: "session"}
	set := TaskContextUpdate{
		Actor: meta.Actor, DeviceID: meta.DeviceID, SessionID: meta.SessionID,
		Operation: "set", TaskID: "task", Revision: 1, DisplayTitle: "Initial task",
	}
	if _, err := reg.Apply(t.Context(), set); err != nil {
		t.Fatal(err)
	}
	lease := &failingTaskAwareLease{stop: make(chan struct{})}
	reg.Activate(t.Context(), meta, lease)
	update := set
	update.Operation = "update"
	update.Revision = 2
	update.DisplayTitle = "Updated task"
	ack, err := reg.Apply(t.Context(), update)
	if err != nil {
		t.Fatalf("presentation metadata failure became Computer Use failure: %v", err)
	}
	if ack.Status != "generic_fallback" || ack.Rendered {
		t.Fatalf("fallback ack=%+v", ack)
	}
}
