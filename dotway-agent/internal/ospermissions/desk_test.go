package ospermissions

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
)

func TestDeskWritesOnePermissionForTheApp(t *testing.T) {
	dir := t.TempDir()
	d := NewDesk(dir, SystemGNOME, "2")
	if err := d.Publish(Item{ID: screen, Pending: "badge"}); err != nil {
		t.Fatal(err)
	}
	state, err := Read(dir)
	if err != nil || state.System != SystemGNOME || len(state.Items) != 1 || state.Items[0].Pending != "badge" || time.Since(state.UpdatedAt) > time.Minute {
		t.Fatalf("%+v %v", state, err)
	}
	info, _ := os.Stat(filepath.Join(dir, stateFile))
	time.Sleep(15 * time.Millisecond)
	if err = d.Publish(Item{ID: screen, Pending: "badge"}); err != nil {
		t.Fatal(err)
	}
	if later, _ := os.Stat(filepath.Join(dir, stateFile)); !later.ModTime().Equal(info.ModTime()) {
		t.Error("written again without a change")
	}
	if err = d.GuideDone(Item{ID: screen}); err != nil || !d.Guided() {
		t.Fatal(err)
	}
	d.Leave()
	if state, _ = Read(dir); !state.UpdatedAt.IsZero() {
		t.Error("the state looks present without an Agent")
	}
	if next := NewDesk(dir, SystemGNOME, "3"); !next.Guided() || !next.Guided(screen) {
		t.Error("the next Agent asks again")
	} else if next.Guided(screen, computer.PermissionRemoteInput) {
		t.Error("the person was never asked about the input")
	}
	// An older state did not say what was asked. It was the screen.
	d.state.Guide.Asked = nil
	if err = d.Publish(Item{ID: screen, Last: "declined"}); err != nil {
		t.Fatal(err)
	}
	if older := NewDesk(dir, SystemGNOME, "3"); !older.Guided(screen) || older.Guided(computer.PermissionRemoteInput) {
		t.Error("an older state is misread")
	}
	if err = d.GuideDone(Item{ID: screen}, Item{ID: computer.PermissionRemoteInput}); err != nil || !NewDesk(dir, SystemGNOME, "3").Guided(screen, computer.PermissionRemoteInput) {
		t.Error(err, "asked about both, and not known")
	}
	// The Mac side does not take the state of another system, or the reverse.
	raw := `{"schema":1,"updated_at":"2026-12-31T00:00:00Z","system":"other","guide":{},"items":[{"id":"screen_recording"}]}`
	if os.WriteFile(filepath.Join(dir, stateFile), []byte(raw), 0o600) != nil {
		t.Fatal()
	}
	if _, err = Read(dir); err == nil {
		t.Error("unknown system accepted")
	}
}

func TestDeskAnswersTheRequestsOfThePerson(t *testing.T) {
	dir := t.TempDir()
	if err := Forget(t.Context(), dir, screen); !errors.Is(err, ErrAgentSilent) {
		t.Fatalf("without an Agent: %v", err)
	}
	d := NewDesk(dir, SystemGNOME, "2")
	if err := d.Publish(Item{ID: screen}); err != nil {
		t.Fatal(err)
	}
	type seen struct{ forget bool }
	got := make(chan seen, 4)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	answers := []string{"", "", "locked"}
	go func() {
		for i := 0; i < len(answers) && ctx.Err() == nil; time.Sleep(time.Millisecond) {
			if id, _, forget, ok := d.Next(); ok {
				got <- seen{forget}
				_ = d.Answer(id, answers[i], Item{ID: screen})
				i++
			}
		}
	}()
	if err := Ask(t.Context(), dir, screen); err != nil || (<-got).forget {
		t.Fatalf("ask: %v", err)
	}
	if err := Forget(t.Context(), dir, screen); err != nil || !(<-got).forget {
		t.Fatalf("forget: %v", err)
	}
	var refused *RequestError
	if err := Ask(t.Context(), dir, screen); !errors.As(err, &refused) || refused.Code != "locked" {
		t.Fatalf("refused: %v", err)
	}
	if _, _, _, ok := d.Next(); ok {
		t.Fatal("answered twice")
	}
	if Ask(t.Context(), dir, "input_monitoring") == nil {
		t.Fatal("unknown permission")
	}
	for name, r := range map[string]request{
		"old":   {Schema: 1, ID: "00000000000000aa", Permission: screen, At: time.Now().Add(-requestLimit - time.Second)},
		"other": {Schema: 1, ID: "00000000000000ab", Permission: access, At: time.Now()},
	} {
		if err := writeJSON(filepath.Join(dir, requestFile), r); err != nil {
			t.Fatal(err)
		}
		if _, _, _, ok := d.Next(); ok {
			t.Errorf("%s request taken", name)
		}
	}
}

// macOS gives its permissions back only in System Settings.
func TestForgetIsNotForMacOS(t *testing.T) {
	dir := t.TempDir()
	m := New(dir, "1", &fakeMac{}, t.Logf)
	if err := m.change(func(*State) {}); err != nil {
		t.Fatal(err)
	}
	if err := Forget(t.Context(), dir, computer.PermissionScreenRecording); err == nil || errors.Is(err, ErrAgentSilent) {
		t.Fatalf("err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, requestFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a request was left for the Agent")
	}
}
