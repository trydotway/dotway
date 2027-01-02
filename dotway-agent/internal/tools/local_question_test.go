package tools

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

type questionMarkBackend struct {
	goldenBackend
	question, portal *bool
}

func (b questionMarkBackend) CheckCaptureSession(ctx context.Context) error {
	*b.question = *b.question || computer.LocalQuestion(ctx)
	*b.portal = *b.portal || computer.PortalDisplayObservation(ctx)
	return nil
}

// Only ask_user carries the mark that lets a question appear without the
// consent for a capture, and it never carries the mark for a capture.
func TestOnlyAskUserIsALocalQuestion(t *testing.T) {
	question, portal := false, false
	v := &visionRuntime{
		backend: questionMarkBackend{question: &question, portal: &portal}, blocked: func() bool { return false }, indicator: &promptIndicatorFixture{},
	}
	v.calls = make(chan struct{}, 1)
	v.watches = map[desktopActor]*desktopWatch{}
	ctx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{Actor: "owner", DeviceID: "device", SessionID: "session", ComputerUse: true})
	for name, handler := range map[string]engine.Handler{
		"desktop.ask_user": v.askBadgeUser, "desktop.ask_user_status": v.badgeUserStatus, "screen.capture": v.screenCapture,
		"desktop.click": v.desktopClick, "desktop.type": v.desktopType, "desktop.capabilities": v.desktopCapabilities, "desktop.find_elements": v.desktopFindElements,
	} {
		question, portal = false, false
		_, _ = v.guard(handler, name, true)(ctx, promptArgs())
		if question != (name == "desktop.ask_user") || portal != (name == "screen.capture") {
			t.Errorf("%s: question=%v portal=%v", name, question, portal)
		}
		v.cancelBadgePrompt()
		for end := time.Now().Add(time.Second); v.promptWaiting() && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		}
	}
}

// questionLease behaves like the Wayland badge: it can wait after an answer,
// but never stands for a capture.
type questionLease struct {
	goldenLease
	log *questionLog
}

type questionLog struct {
	mu     sync.Mutex
	events []string
}

func (l *questionLog) add(event string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, event)
}

func (l *questionLease) Close() error {
	l.log.add("badge closed")
	return l.goldenLease.Close()
}
func (l *questionLease) CollapsePrompt(context.Context) error     { l.log.add("collapsed"); return nil }
func (l *questionLease) PresentationCurrent(context.Context) bool { return !l.closed.Load() }
func (l *questionLease) Follow(context.Context) bool              { return false }
func (l *questionLease) Present(_ context.Context, mode computer.ControlMode) error {
	if mode != computer.ControlStandby {
		return computer.ErrUnavailable
	}
	return nil
}

type questionIndicator struct {
	log      *questionLog
	decision *computer.PromptDecision
}

func (f *questionIndicator) BeginControl(_ context.Context, r computer.ControlIndicatorRequest) (computer.ControlLease, error) {
	if r.Prompt != nil {
		f.decision = r.Prompt
		return &questionLease{goldenLease: goldenLease{stop: make(chan struct{})}, log: f.log}, nil
	}
	f.log.add("capture sign")
	return &goldenLease{stop: make(chan struct{})}, nil
}

type questionCaptureBackend struct {
	goldenBackend
	log *questionLog
}

// The badge that waits after an answer is gone before a capture begins.
func TestAnsweredQuestionIsGoneBeforeACapture(t *testing.T) {
	log := &questionLog{}
	f := &questionIndicator{log: log}
	v := &visionRuntime{backend: questionCaptureBackend{log: log}, blocked: func() bool { return false }, indicator: f, scopes: deviceGrant{}}
	registry, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if err := registerVisionRuntime(registry, v); err != nil {
		t.Fatal(err)
	}
	ctx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{Actor: "owner", DeviceID: "device", SessionID: "session", ComputerUse: true, SessionDone: make(chan struct{})})
	out, err := v.askBadgeUser(ctx, promptArgs())
	id := promptState(t, out, err)["prompt_id"].(string)
	f.decision.SelectLocal(0)
	if s := waitBadgeResult(t, v, ctx, id); s["status"] != "selected" {
		t.Fatal(s)
	}
	_, _ = registry.Call(ctx, "screen.capture", map[string]any{})
	log.mu.Lock()
	defer log.mu.Unlock()
	if want := []string{"collapsed", "badge closed", "capture sign"}; !slices.Equal(log.events, want) {
		t.Fatalf("order %v, want %v", log.events, want)
	}
}
