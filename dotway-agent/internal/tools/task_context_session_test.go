package tools

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

func pendingTaskTitles(r *TaskContextRegistry) (records, titles int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rec := range r.records {
		if rec.title != "" {
			titles++
		}
	}
	return len(r.records), titles
}

// Some AI hosts open a new MCP session for every tool call. The waiting badge
// belongs to the same owner on the same connection, so it must be reused
// instead of being closed and rebuilt on each call. The previous session's
// title must not be shown after that handoff.
func TestSpec009WaitingBadgeSurvivesPerCallSessions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &presentationFactory{}
		reg := NewTaskContextRegistry()
		v := &visionRuntime{backend: goldenBackend{}, indicator: f, scopes: deviceGrant{}, taskContexts: reg}
		connection := make(chan struct{})
		call := func(session string) {
			t.Helper()
			ctx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{Actor: "alice", DeviceID: "qa", SessionID: session, SessionDone: connection, ComputerUse: true})
			if _, err := v.withControlIndicator(ctx, "screen.capture", nil, func(_ context.Context, _ map[string]any) (any, error) { return "done", nil }); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}
		if _, err := reg.Apply(t.Context(), TaskContextUpdate{Actor: "alice", DeviceID: "qa", SessionID: "s0", Operation: "set", TaskID: "a", Revision: 1, DisplayTitle: "First task"}); err != nil {
			t.Fatal(err)
		}
		call("s0")
		for i := 1; i <= 5; i++ {
			call(fmt.Sprintf("s%d", i))
			time.Sleep(2 * time.Second)
		}
		if len(f.created) != 1 {
			t.Fatalf("badge was rebuilt for each session: %d windows", len(f.created))
		}
		d := f.created[0]
		if last := d.titles[len(d.titles)-1]; last != "" {
			t.Fatalf("previous session title stayed visible: %q", last)
		}
		if got := reg.Title(engine.ExecutionMeta{Actor: "alice", DeviceID: "qa", SessionID: "s5"}); got != "" {
			t.Fatalf("title crossed to another session: %q", got)
		}
		if d.modes[len(d.modes)-1] != computer.ControlStandby {
			t.Fatal(d.modes)
		}
		v.revokePresentation()
	})
}

func TestSpec009TaskContextRecordsAreBounded(t *testing.T) {
	reg := NewTaskContextRegistry()
	for i := range 1000 {
		meta := engine.ExecutionMeta{Actor: "owner", DeviceID: "pc", SessionID: fmt.Sprintf("s%d", i)}
		if i%2 == 0 {
			if _, err := reg.Apply(t.Context(), TaskContextUpdate{Actor: meta.Actor, DeviceID: meta.DeviceID, SessionID: meta.SessionID, Operation: "set", TaskID: "t", Revision: 1, DisplayTitle: "Task"}); err != nil {
				t.Fatal(err)
			}
		}
		lease := newTaskContextLeaseFixture()
		reg.Activate(t.Context(), meta, lease)
		reg.RetireLease(lease, "call_finished")
	}
	if n, titles := pendingTaskTitles(reg); n > maxTaskContextRecords || titles > maxTaskContextRecords {
		t.Fatalf("records=%d titles=%d", n, titles)
	}
	// The active record is never the one evicted.
	meta := engine.ExecutionMeta{Actor: "owner", DeviceID: "pc", SessionID: "active"}
	if _, err := reg.Apply(t.Context(), TaskContextUpdate{Actor: meta.Actor, DeviceID: meta.DeviceID, SessionID: meta.SessionID, Operation: "set", TaskID: "t", Revision: 5, DisplayTitle: "Kept"}); err != nil {
		t.Fatal(err)
	}
	reg.Activate(t.Context(), meta, newTaskContextLeaseFixture())
	reg.mu.Lock()
	for i := range 2 * maxTaskContextRecords {
		reg.records[taskContextBinding{device: "pc", actor: "owner", session: fmt.Sprintf("x%d", i)}] = taskContextRecord{revision: 1, updatedAt: time.Now()}
	}
	reg.trimLocked()
	reg.mu.Unlock()
	if got := reg.Title(meta); got != "Kept" {
		t.Fatalf("active title evicted: %q", got)
	}
}

// A title sent before Computer Use starts is kept only for a short time.
func TestSpec009PendingTaskTitleExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reg := NewTaskContextRegistry()
		meta := engine.ExecutionMeta{Actor: "owner", DeviceID: "pc", SessionID: "s"}
		in := TaskContextUpdate{Actor: meta.Actor, DeviceID: meta.DeviceID, SessionID: meta.SessionID, Operation: "set", TaskID: "t", Revision: 3, DisplayTitle: "Private wording"}
		if _, err := reg.Apply(t.Context(), in); err != nil {
			t.Fatal(err)
		}
		time.Sleep(taskContextPendingTTL - time.Second)
		if reg.Title(meta) == "" {
			t.Fatal("expired early")
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if _, titles := pendingTaskTitles(reg); titles != 0 {
			t.Fatal("unused title retained")
		}
		in.Revision = 2
		if _, err := reg.Apply(t.Context(), in); err == nil {
			t.Fatal("expiry lost the revision fence")
		}
		// A visible title is not affected by the pending limit.
		in.Revision = 4
		if _, err := reg.Apply(t.Context(), in); err != nil {
			t.Fatal(err)
		}
		lease := newTaskContextLeaseFixture()
		reg.Activate(t.Context(), meta, lease)
		time.Sleep(2 * taskContextPendingTTL)
		synctest.Wait()
		if reg.Title(meta) == "" {
			t.Fatal("active title expired")
		}
		reg.RetireAll("done")
	})
}

func TestSpec009TaskContextReportsRetirementWithoutContent(t *testing.T) {
	reg := NewTaskContextRegistry()
	type event struct {
		reason string
		m      TaskContextMetrics
	}
	var events []event
	reg.OnRetire = func(reason string, m TaskContextMetrics) { events = append(events, event{reason, m}) }
	meta := engine.ExecutionMeta{Actor: "owner", DeviceID: "pc", SessionID: "s"}
	in := TaskContextUpdate{Actor: meta.Actor, DeviceID: meta.DeviceID, SessionID: meta.SessionID, Operation: "set", TaskID: "t", Revision: 2, DisplayTitle: "Task"}
	if _, err := reg.Apply(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	in.Revision = 1
	_, _ = reg.Apply(t.Context(), in)
	lease := newTaskContextLeaseFixture()
	reg.Activate(t.Context(), meta, lease)
	reg.RetireLease(lease, "presentation_retired") // the title only leaves the screen
	reg.RetireAll("local_stop")
	if len(events) != 1 || events[0].reason != "local_stop" || events[0].m.Accepted != 1 || events[0].m.Rejected != 1 || events[0].m.LastRevision != 2 {
		t.Fatalf("%+v", events)
	}
	// Clients that never send a title produce no extra log lines.
	other := engine.ExecutionMeta{Actor: "owner", DeviceID: "pc", SessionID: "legacy"}
	lease = newTaskContextLeaseFixture()
	reg.Activate(t.Context(), other, lease)
	reg.RetireLease(lease, "call_finished")
	if len(events) != 1 {
		t.Fatalf("%+v", events)
	}
}
