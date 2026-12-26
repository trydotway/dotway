package desktopruntime

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func inputFixture(t *testing.T, fence InputFence, maxQueue int) (*Runtime, Target, CaptureResult, *syntheticInputBackend) {
	t.Helper()
	r, err := Open(t.Context(), Config{
		Mode: "synthetic", MaxConcurrent: 2, MaxInputQueue: maxQueue,
		DefaultTimeout: time.Second, MaxPixels: 32 << 20,
		Platform: "test", Architecture: "test", InputFence: fence,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	targets, err := r.Targets(t.Context(), TargetQuery{})
	if err != nil || len(targets) != 1 {
		t.Fatalf("targets=%#v err=%v", targets, err)
	}
	target := targets[0]
	region := Rect{X: 100, Y: 50, Width: 400, Height: 200}
	frame, err := r.Capture(t.Context(), CaptureRequest{
		RequestID: "frame", TargetID: target.ID, Region: &region,
		Output: Output{Format: "raw_rgba8", MaxWidth: 200, MaxHeight: 100},
	})
	if err != nil {
		t.Fatal(err)
	}
	backend, ok := r.inputBackend.(*syntheticInputBackend)
	if !ok {
		t.Fatalf("backend=%T", r.inputBackend)
	}
	return r, target, frame, backend
}

func actionContext(target Target, frame CaptureResult) InputActionContext {
	return InputActionContext{
		TargetID: target.ID, SessionGeneration: target.SessionGeneration,
		TopologyGeneration: target.TopologyGeneration, FrameID: frame.FrameID,
	}
}

func keyboardContext(target Target) InputActionContext {
	return InputActionContext{
		TargetID: target.ID, SessionGeneration: target.SessionGeneration,
		TopologyGeneration: target.TopologyGeneration,
	}
}

func waitUntil(t *testing.T, timeout time.Duration, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("condition not reached before timeout")
}

func TestInputPointerRequiresCurrentFrameAndMapsObservedCoordinates(t *testing.T) {
	r, target, frame, backend := inputFixture(t, nil, 4)
	rec, err := r.Move(t.Context(), MoveInputRequest{
		RequestID: "move", Context: actionContext(target, frame),
		Point: InputPoint{X: 10, Y: 20},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Phase != "sequence_completed" || rec.Backend != "synthetic" {
		t.Fatalf("receipt=%#v", rec)
	}
	events := backend.eventsSnapshot()
	if len(events) != 1 || events[0].Kind != "move" || events[0].Point != (InputPoint{X: 120, Y: 90}) {
		t.Fatalf("events=%#v", events)
	}

	_, err = r.Move(t.Context(), MoveInputRequest{
		RequestID: "missing-frame", Context: keyboardContext(target),
		Point: InputPoint{X: 1, Y: 1},
	})
	if err == nil || categoryOf(err) != "INVALID_REQUEST" {
		t.Fatalf("missing FrameID err=%v", err)
	}
	if len(backend.eventsSnapshot()) != 1 {
		t.Fatal("invalid pointer request dispatched")
	}
}

func TestStaleFrameAndTargetBlockBeforeSend(t *testing.T) {
	r, target, frame, backend := inputFixture(t, nil, 4)
	if err := r.ResetSyntheticTopology(); err != nil {
		t.Fatal(err)
	}
	rec, err := r.Click(t.Context(), ClickInputRequest{
		RequestID: "stale", Context: actionContext(target, frame),
		Point: InputPoint{X: 1, Y: 1}, Button: "left", Count: 1,
	})
	if err == nil || categoryOf(err) != "TARGET_CHANGED" || rec.Phase != "blocked_before_send" {
		t.Fatalf("receipt=%#v err=%v", rec, err)
	}
	if len(backend.eventsSnapshot()) != 0 {
		t.Fatal("stale action dispatched")
	}
}

func TestExpectedContextRequiresFence(t *testing.T) {
	r, target, frame, backend := inputFixture(t, nil, 4)
	ac := actionContext(target, frame)
	ac.ExpectedContext = "scope-1"
	ac.FenceGeneration = 3
	rec, err := r.Move(t.Context(), MoveInputRequest{Context: ac, Point: InputPoint{X: 1, Y: 1}})
	if err == nil || categoryOf(err) != "SCOPE_DENIED" || rec.Phase != "blocked_before_send" {
		t.Fatalf("receipt=%#v err=%v", rec, err)
	}
	if len(backend.eventsSnapshot()) != 0 {
		t.Fatal("unfenced integration context dispatched")
	}
}

func TestClickScrollAndDragHighLevelSequences(t *testing.T) {
	r, target, frame, backend := inputFixture(t, nil, 4)
	ac := actionContext(target, frame)

	if rec, err := r.Click(t.Context(), ClickInputRequest{
		RequestID: "click", Context: ac, Point: InputPoint{X: 5, Y: 5}, Button: "left", Count: 2,
	}); err != nil || rec.Phase != "sequence_completed" {
		t.Fatalf("click receipt=%#v err=%v", rec, err)
	}
	events := backend.eventsSnapshot()
	if len(events) != 5 || events[0].Kind != "move" ||
		events[1] != (SyntheticInputEvent{Kind: "button", Button: "left", Down: true}) ||
		events[2] != (SyntheticInputEvent{Kind: "button", Button: "left", Down: false}) ||
		events[3] != (SyntheticInputEvent{Kind: "button", Button: "left", Down: true}) ||
		events[4] != (SyntheticInputEvent{Kind: "button", Button: "left", Down: false}) {
		t.Fatalf("click events=%#v", events)
	}

	backend.mu.Lock()
	backend.events = nil
	backend.effects = 0
	backend.mu.Unlock()
	if rec, err := r.Scroll(t.Context(), ScrollInputRequest{
		Context: ac, Point: InputPoint{X: 9, Y: 8}, DX: 4, DY: -7,
	}); err != nil || rec.Phase != "sequence_completed" {
		t.Fatalf("scroll receipt=%#v err=%v", rec, err)
	}
	events = backend.eventsSnapshot()
	if len(events) != 2 || events[1].Kind != "scroll" || events[1].DX != 4 || events[1].DY != -7 {
		t.Fatalf("scroll events=%#v", events)
	}

	backend.mu.Lock()
	backend.events = nil
	backend.effects = 0
	backend.mu.Unlock()
	if rec, err := r.Drag(t.Context(), DragInputRequest{
		Context: ac, From: InputPoint{X: 0, Y: 0}, To: InputPoint{X: 20, Y: 10},
		Button: "left", Steps: 4,
	}); err != nil || rec.Phase != "sequence_completed" {
		t.Fatalf("drag receipt=%#v err=%v", rec, err)
	}
	events = backend.eventsSnapshot()
	if len(events) != 7 || events[0].Kind != "move" ||
		events[1] != (SyntheticInputEvent{Kind: "button", Button: "left", Down: true}) ||
		events[len(events)-1] != (SyntheticInputEvent{Kind: "button", Button: "left", Down: false}) {
		t.Fatalf("drag events=%#v", events)
	}
}

func TestInputValidationBoundsProduceNoEvents(t *testing.T) {
	r, target, frame, backend := inputFixture(t, nil, 4)
	ac := actionContext(target, frame)
	cases := []struct {
		name string
		run  func() (InputReceipt, error)
	}{
		{"point", func() (InputReceipt, error) {
			return r.Move(t.Context(), MoveInputRequest{Context: ac, Point: InputPoint{X: 200, Y: 0}})
		}},
		{"button", func() (InputReceipt, error) {
			return r.Click(t.Context(), ClickInputRequest{Context: ac, Point: InputPoint{}, Button: "x1"})
		}},
		{"count", func() (InputReceipt, error) {
			return r.Click(t.Context(), ClickInputRequest{Context: ac, Point: InputPoint{}, Button: "left", Count: 4})
		}},
		{"scroll", func() (InputReceipt, error) {
			return r.Scroll(t.Context(), ScrollInputRequest{Context: ac, Point: InputPoint{}, DY: 121})
		}},
		{"drag steps", func() (InputReceipt, error) {
			return r.Drag(t.Context(), DragInputRequest{Context: ac, Button: "left", Steps: 65})
		}},
		{"drag duration", func() (InputReceipt, error) {
			return r.Drag(t.Context(), DragInputRequest{Context: ac, Button: "left", Steps: 2, Duration: 501 * time.Millisecond})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := len(backend.eventsSnapshot())
			rec, err := tc.run()
			if err == nil || rec.Phase != "blocked_before_send" {
				t.Fatalf("receipt=%#v err=%v", rec, err)
			}
			if len(backend.eventsSnapshot()) != before {
				t.Fatal("invalid request dispatched")
			}
		})
	}
}

func TestPhysicalInputConflictBlocksAndNeverReleasesUserState(t *testing.T) {
	r, target, frame, backend := inputFixture(t, nil, 4)
	backend.setPhysical(PhysicalInputState{
		Supported: true,
		Buttons:   map[string]bool{"left": true},
		Modifiers: map[string]bool{"shift": true},
	})
	rec, err := r.Click(t.Context(), ClickInputRequest{
		Context: actionContext(target, frame), Point: InputPoint{X: 1, Y: 1}, Button: "left",
	})
	if err == nil || categoryOf(err) != "INPUT_CONFLICT" || rec.Phase != "blocked_before_send" {
		t.Fatalf("click receipt=%#v err=%v", rec, err)
	}
	rec, err = r.Key(t.Context(), KeyInputRequest{
		Context: keyboardContext(target), Chord: KeyChord{Key: "s", Modifiers: []string{"ctrl"}},
	})
	if err == nil || categoryOf(err) != "INPUT_CONFLICT" || rec.Phase != "blocked_before_send" {
		t.Fatalf("key receipt=%#v err=%v", rec, err)
	}
	if len(backend.eventsSnapshot()) != 0 {
		t.Fatal("physical conflict dispatched synthetic release/effect")
	}
	state, _ := backend.PhysicalState(t.Context(), target)
	if !state.Buttons["left"] || !state.Modifiers["shift"] {
		t.Fatalf("user-held state changed: %#v", state)
	}
}

func TestPartialDispatchCleansOwnedButtonAndNeverReplays(t *testing.T) {
	r, target, frame, backend := inputFixture(t, nil, 4)
	backend.setFault(2, true, "BACKEND_FAILED")
	rec, err := r.Click(t.Context(), ClickInputRequest{
		RequestID: "partial", Context: actionContext(target, frame),
		Point: InputPoint{X: 2, Y: 3}, Button: "left",
	})
	if err == nil || categoryOf(err) != "INPUT_OUTCOME_UNKNOWN" ||
		rec.Phase != "outcome_unknown" || rec.Cleanup != "complete" {
		t.Fatalf("receipt=%#v err=%v", rec, err)
	}
	events := backend.eventsSnapshot()
	if len(events) != 3 ||
		events[1] != (SyntheticInputEvent{Kind: "button", Button: "left", Down: true}) ||
		events[2] != (SyntheticInputEvent{Kind: "button", Button: "left", Down: false}) {
		t.Fatalf("events=%#v", events)
	}
	downs := 0
	for _, event := range events {
		if event.Kind == "button" && event.Down {
			downs++
		}
	}
	if downs != 1 {
		t.Fatalf("button-down count=%d events=%#v", downs, events)
	}
}

func TestFailureBeforeFirstDispatchIsBlockedBeforeSend(t *testing.T) {
	r, target, frame, backend := inputFixture(t, nil, 4)
	backend.setFault(1, false, "BACKEND_FAILED")
	rec, err := r.Move(t.Context(), MoveInputRequest{
		Context: actionContext(target, frame), Point: InputPoint{X: 2, Y: 3},
	})
	if err == nil || categoryOf(err) != "BACKEND_FAILED" || rec.Phase != "blocked_before_send" {
		t.Fatalf("receipt=%#v err=%v", rec, err)
	}
	if len(backend.eventsSnapshot()) != 0 {
		t.Fatal("pre-dispatch fault recorded effect")
	}
}

func TestFenceRevalidatedBetweenDragEffectsAndCleanupRuns(t *testing.T) {
	var mu sync.Mutex
	var stages []FenceCheck
	fence := func(_ context.Context, check FenceCheck) error {
		mu.Lock()
		stages = append(stages, check)
		mu.Unlock()
		if check.Stage == FenceBetweenEffects && check.SequenceIndex == 2 {
			return &Error{Category: "STOPPED", Message: "test stop"}
		}
		return nil
	}
	r, target, frame, backend := inputFixture(t, fence, 4)
	ac := actionContext(target, frame)
	ac.ExpectedContext = "scope-1"
	ac.FenceGeneration = 9
	rec, err := r.Drag(t.Context(), DragInputRequest{
		Context: ac, From: InputPoint{}, To: InputPoint{X: 20, Y: 10},
		Button: "left", Steps: 4,
	})
	if err == nil || categoryOf(err) != "INPUT_OUTCOME_UNKNOWN" ||
		rec.Phase != "outcome_unknown" || rec.Cleanup != "complete" {
		t.Fatalf("receipt=%#v err=%v", rec, err)
	}
	events := backend.eventsSnapshot()
	if len(events) != 3 ||
		events[0].Kind != "move" ||
		events[1] != (SyntheticInputEvent{Kind: "button", Button: "left", Down: true}) ||
		events[2] != (SyntheticInputEvent{Kind: "button", Button: "left", Down: false}) {
		t.Fatalf("events=%#v", events)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(stages) < 4 || stages[0].Stage != FenceBeforeQueue || stages[1].Stage != FenceBeforeDispatch {
		t.Fatalf("stages=%#v", stages)
	}
}

func TestInputLaneSerializesAndQueueIsBounded(t *testing.T) {
	r, target, frame, backend := inputFixture(t, nil, 1)
	block := make(chan struct{})
	backend.setBlock(block)
	ac := actionContext(target, frame)

	type result struct {
		rec InputReceipt
		err error
	}
	firstCh := make(chan result, 1)
	go func() {
		rec, err := r.Move(context.Background(), MoveInputRequest{
			RequestID: "one", Context: ac, Point: InputPoint{X: 1, Y: 1},
		})
		firstCh <- result{rec, err}
	}()
	waitUntil(t, time.Second, func() bool { return len(r.inputLane) == 1 })

	secondCh := make(chan result, 1)
	go func() {
		rec, err := r.Move(context.Background(), MoveInputRequest{
			RequestID: "two", Context: ac, Point: InputPoint{X: 2, Y: 2},
		})
		secondCh <- result{rec, err}
	}()
	waitUntil(t, time.Second, func() bool { return len(r.inputQueue) == 1 })

	third, err := r.Move(t.Context(), MoveInputRequest{
		RequestID: "three", Context: ac, Point: InputPoint{X: 3, Y: 3},
	})
	if err == nil || categoryOf(err) != "RESOURCE_LIMIT" || third.Phase != "blocked_before_send" {
		t.Fatalf("third receipt=%#v err=%v", third, err)
	}
	close(block)

	for name, ch := range map[string]<-chan result{"first": firstCh, "second": secondCh} {
		select {
		case got := <-ch:
			if got.err != nil || got.rec.Phase != "sequence_completed" {
				t.Fatalf("%s=%#v err=%v", name, got.rec, got.err)
			}
		case <-time.After(time.Second):
			t.Fatalf("%s did not finish", name)
		}
	}
	events := backend.eventsSnapshot()
	if len(events) != 2 || events[0].Point == events[1].Point {
		t.Fatalf("serialized events=%#v", events)
	}
}

func TestCloseCancelsActiveInputAndFencesQueue(t *testing.T) {
	r, target, frame, backend := inputFixture(t, nil, 2)
	block := make(chan struct{})
	backend.setBlock(block)
	ac := actionContext(target, frame)

	done := make(chan struct {
		rec InputReceipt
		err error
	}, 1)
	go func() {
		rec, err := r.Move(context.Background(), MoveInputRequest{Context: ac, Point: InputPoint{X: 1, Y: 1}})
		done <- struct {
			rec InputReceipt
			err error
		}{rec, err}
	}()
	waitUntil(t, time.Second, func() bool { return len(r.inputLane) == 1 })

	if err := r.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	select {
	case got := <-done:
		if got.err == nil || got.rec.Phase != "blocked_before_send" || categoryOf(got.err) != "CANCELED" {
			t.Fatalf("action after close rec=%#v err=%v", got.rec, got.err)
		}
	case <-time.After(time.Second):
		t.Fatal("active action did not stop")
	}
	if len(backend.eventsSnapshot()) != 0 {
		t.Fatal("close-canceled input dispatched")
	}
}

func TestKeyboardNoFrameRequiredAndModifierOrderDeterministic(t *testing.T) {
	r, target, _, backend := inputFixture(t, nil, 4)
	rec, err := r.Key(t.Context(), KeyInputRequest{
		RequestID: "save", Context: keyboardContext(target),
		Chord: KeyChord{Key: "S", Modifiers: []string{"shift", "ctrl"}}, Repeat: 1,
	})
	if err != nil || rec.Phase != "sequence_completed" {
		t.Fatalf("receipt=%#v err=%v", rec, err)
	}
	events := backend.eventsSnapshot()
	want := []SyntheticInputEvent{
		{Kind: "key", Key: "ctrl", Down: true},
		{Kind: "key", Key: "shift", Down: true},
		{Kind: "key", Key: "s", Down: true},
		{Kind: "key", Key: "s", Down: false},
		{Kind: "key", Key: "shift", Down: false},
		{Kind: "key", Key: "ctrl", Down: false},
	}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("events=%#v want=%#v", events, want)
	}
}

func TestKeyboardOptionalStaleFrameStillFails(t *testing.T) {
	r, target, frame, backend := inputFixture(t, nil, 4)
	ac := keyboardContext(target)
	ac.FrameID = frame.FrameID
	if err := r.ResetSyntheticTopology(); err != nil {
		t.Fatal(err)
	}
	rec, err := r.Key(t.Context(), KeyInputRequest{Context: ac, Chord: KeyChord{Key: "enter"}})
	if err == nil || categoryOf(err) != "TARGET_CHANGED" || rec.Phase != "blocked_before_send" {
		t.Fatalf("receipt=%#v err=%v", rec, err)
	}
	if len(backend.eventsSnapshot()) != 0 {
		t.Fatal("stale keyboard context dispatched")
	}
}

func TestKeyVocabularyAndBounds(t *testing.T) {
	r, target, _, backend := inputFixture(t, nil, 4)
	ac := keyboardContext(target)
	cases := []KeyInputRequest{
		{Context: ac, Chord: KeyChord{Key: "é"}},
		{Context: ac, Chord: KeyChord{Key: "f25"}},
		{Context: ac, Chord: KeyChord{Key: "s", Modifiers: []string{"ctrl", "ctrl"}}},
		{Context: ac, Chord: KeyChord{Key: "s", Modifiers: []string{"hyper"}}},
		{Context: ac, Chord: KeyChord{Key: "s"}, Repeat: 17},
	}
	for _, req := range cases {
		rec, err := r.Key(t.Context(), req)
		if err == nil || rec.Phase != "blocked_before_send" {
			t.Fatalf("req=%#v receipt=%#v err=%v", req, rec, err)
		}
	}
	if len(backend.eventsSnapshot()) != 0 {
		t.Fatal("invalid key requests dispatched")
	}
}

func TestTypeTextPreservesUnicodeIntentAndNoTextInReceipt(t *testing.T) {
	r, target, _, backend := inputFixture(t, nil, 4)
	const value = "Tiếng Việt 👋"
	rec, err := r.TypeText(t.Context(), TypeTextInputRequest{
		RequestID: "type-1", Context: keyboardContext(target), Text: value,
	})
	if err != nil || rec.Phase != "sequence_completed" {
		t.Fatalf("receipt=%#v err=%v", rec, err)
	}
	var got strings.Builder
	for _, event := range backend.eventsSnapshot() {
		if event.Kind != "text" {
			t.Fatalf("event=%#v", event)
		}
		got.WriteString(event.Text)
	}
	if got.String() != value {
		t.Fatalf("got=%q want=%q", got.String(), value)
	}
	typ := reflect.TypeOf(rec)
	if _, ok := typ.FieldByName("Text"); ok {
		t.Fatal("InputReceipt exposes typed text")
	}
}

func TestTypeTextUnsupportedAndBounds(t *testing.T) {
	r, target, _, backend := inputFixture(t, nil, 4)
	ac := keyboardContext(target)
	cases := []TypeTextInputRequest{
		{Context: ac, Text: string([]byte{0xff})},
		{Context: ac, Text: string([]byte{'a', 0, 'b'})},
		{Context: ac, Text: "x", Delay: 501 * time.Millisecond},
		{Context: ac, Text: strings.Repeat("x", (64<<10)+1)},
	}
	for _, req := range cases {
		rec, err := r.TypeText(t.Context(), req)
		if err == nil || rec.Phase != "blocked_before_send" {
			t.Fatalf("receipt=%#v err=%v", rec, err)
		}
	}
	if len(backend.eventsSnapshot()) != 0 {
		t.Fatal("invalid TypeText dispatched")
	}
}

func TestPartialKeyDispatchCleansModifiersAndReportsUnknown(t *testing.T) {
	r, target, _, backend := inputFixture(t, nil, 4)
	backend.setFault(2, true, "BACKEND_FAILED")
	rec, err := r.Key(t.Context(), KeyInputRequest{
		Context: keyboardContext(target), Chord: KeyChord{Key: "s", Modifiers: []string{"ctrl"}},
	})
	if err == nil || categoryOf(err) != "INPUT_OUTCOME_UNKNOWN" ||
		rec.Phase != "outcome_unknown" || rec.Cleanup != "complete" {
		t.Fatalf("receipt=%#v err=%v", rec, err)
	}
	events := backend.eventsSnapshot()
	if len(events) != 4 ||
		events[0] != (SyntheticInputEvent{Kind: "key", Key: "ctrl", Down: true}) ||
		events[1] != (SyntheticInputEvent{Kind: "key", Key: "s", Down: true}) ||
		events[2] != (SyntheticInputEvent{Kind: "key", Key: "s", Down: false}) ||
		events[3] != (SyntheticInputEvent{Kind: "key", Key: "ctrl", Down: false}) {
		t.Fatalf("events=%#v", events)
	}
}

func TestFenceGenericErrorIsRedactedToScopeDenied(t *testing.T) {
	fence := func(context.Context, FenceCheck) error {
		return errors.New("secret internal state should not escape")
	}
	r, target, frame, backend := inputFixture(t, fence, 4)
	ac := actionContext(target, frame)
	ac.ExpectedContext = "scope"
	rec, err := r.Move(t.Context(), MoveInputRequest{Context: ac, Point: InputPoint{X: 1, Y: 1}})
	if err == nil || categoryOf(err) != "SCOPE_DENIED" || strings.Contains(err.Error(), "secret internal") ||
		rec.Phase != "blocked_before_send" {
		t.Fatalf("receipt=%#v err=%v", rec, err)
	}
	if len(backend.eventsSnapshot()) != 0 {
		t.Fatal("rejected fence dispatched")
	}
}

func TestTypeTextFenceStopsRemainingRunesWithoutReplay(t *testing.T) {
	fence := func(_ context.Context, check FenceCheck) error {
		if check.Stage == FenceBetweenEffects && check.SequenceIndex == 1 {
			return &Error{Category: "STOPPED", Message: "test stop"}
		}
		return nil
	}
	r, target, _, backend := inputFixture(t, fence, 4)
	ac := keyboardContext(target)
	ac.ExpectedContext = "scope"
	ac.FenceGeneration = 1
	rec, err := r.TypeText(t.Context(), TypeTextInputRequest{
		Context: ac, Text: "abc",
	})
	if err == nil || categoryOf(err) != "INPUT_OUTCOME_UNKNOWN" || rec.Phase != "outcome_unknown" {
		t.Fatalf("receipt=%#v err=%v", rec, err)
	}
	events := backend.eventsSnapshot()
	if len(events) != 1 || events[0] != (SyntheticInputEvent{Kind: "text", Text: "a"}) {
		t.Fatalf("events=%#v", events)
	}
}

func TestPointerSyntheticGeometryMatrix(t *testing.T) {
	r, target, _, backend := inputFixture(t, nil, 4)
	cases := []struct {
		name   string
		source Rect
		ow, oh int
		point  InputPoint
		want   InputPoint
	}{
		{
			name:   "negative-origin",
			source: Rect{X: -1920, Y: 0, Width: 1920, Height: 1080},
			ow:     960, oh: 540, point: InputPoint{X: 480, Y: 270},
			want: InputPoint{X: -960, Y: 540},
		},
		{
			name:   "retina-two-x-source",
			source: Rect{X: 0, Y: 0, Width: 2880, Height: 1800},
			ow:     1440, oh: 900, point: InputPoint{X: 720, Y: 450},
			want: InputPoint{X: 1440, Y: 900},
		},
		{
			name:   "rotation-normalized-source",
			source: Rect{X: -100, Y: -200, Width: 1200, Height: 800},
			ow:     600, oh: 400, point: InputPoint{X: 599, Y: 399},
			want: InputPoint{X: 1098, Y: 598},
		},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			frameID := r.newID("matrix")
			r.mu.Lock()
			r.frames[frameID] = FrameRef{
				ID: frameID, TargetID: target.ID,
				SessionGeneration:  target.SessionGeneration,
				TopologyGeneration: target.TopologyGeneration,
				Source:             tc.source, OutputWidth: tc.ow, OutputHeight: tc.oh,
				TransformScaleX: float64(tc.source.Width) / float64(tc.ow),
				TransformScaleY: float64(tc.source.Height) / float64(tc.oh),
				CapturedAt:      time.Now(),
			}
			r.mu.Unlock()

			rec, err := r.Move(t.Context(), MoveInputRequest{
				RequestID: tc.name,
				Context: InputActionContext{
					TargetID: target.ID, FrameID: frameID,
					SessionGeneration:  target.SessionGeneration,
					TopologyGeneration: target.TopologyGeneration,
				},
				Point: tc.point,
			})
			if err != nil || rec.Phase != "sequence_completed" {
				t.Fatalf("case %d receipt=%#v err=%v", i, rec, err)
			}
			events := backend.eventsSnapshot()
			got := events[len(events)-1]
			if got.Kind != "move" || got.Point != tc.want {
				t.Fatalf("got=%#v want point=%#v", got, tc.want)
			}
		})
	}
}

func TestKeyUsesCanonicalPunctuationNames(t *testing.T) {
	r, target, _, backend := inputFixture(t, nil, 4)
	for _, tc := range []struct{ key, want string }{
		{"-", "minus"}, {"minus", "minus"}, {"=", "equal"}, {"[", "bracketleft"}, {"\\", "backslash"}, {"`", "backquote"},
	} {
		before := len(backend.eventsSnapshot())
		if _, err := r.Key(t.Context(), KeyInputRequest{
			Context: keyboardContext(target), Chord: KeyChord{Key: tc.key, Modifiers: []string{"ctrl"}},
		}); err != nil {
			t.Fatalf("%q: %v", tc.key, err)
		}
		events := backend.eventsSnapshot()[before:]
		if len(events) != 4 || events[0].Key != "ctrl" || events[1].Key != tc.want {
			t.Fatalf("%q dispatched %#v", tc.key, events)
		}
	}
	if _, err := r.Key(t.Context(), KeyInputRequest{Context: keyboardContext(target), Chord: KeyChord{Key: "!"}}); categoryOf(err) != "INPUT_UNAVAILABLE" {
		t.Fatalf("shifted symbol accepted as a key: %v", err)
	}
}

func TestTypeTextDeadlineCoversPacedText(t *testing.T) {
	r, target, _, backend := inputFixture(t, nil, 4)
	// 60 paced runes take longer than the 1 s default deadline of the fixture.
	text := strings.Repeat("x", 60)
	rec, err := r.TypeText(t.Context(), TypeTextInputRequest{
		Context: keyboardContext(target), Text: text, Delay: 20 * time.Millisecond,
	})
	if err != nil || rec.Phase != "sequence_completed" || len(backend.eventsSnapshot()) != len(text) {
		t.Fatalf("receipt=%#v err=%v events=%d", rec, err, len(backend.eventsSnapshot()))
	}

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	before := len(backend.eventsSnapshot())
	rec, err = r.TypeText(ctx, TypeTextInputRequest{
		Context: keyboardContext(target), Text: text, Delay: 20 * time.Millisecond,
	})
	if categoryOf(err) != "DEADLINE_EXCEEDED" || rec.Phase != "blocked_before_send" || len(backend.eventsSnapshot()) != before {
		t.Fatalf("impossible deadline typed part of the text: receipt=%#v err=%v", rec, err)
	}
}
