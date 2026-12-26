package tools

import (
	"context"
	"errors"
	"image"
	"slices"
	"strings"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
)

// scriptedMind answers from a list, in small pieces like a real model.
type scriptedMind struct {
	answers []string
	asked   []string
	err     error
}

func (m *scriptedMind) Ask(_ context.Context, image, text string, more func(string)) error {
	if !strings.HasPrefix(image, "data:image/jpeg;base64,") {
		return errors.New("no picture")
	}
	m.asked = append(m.asked, text)
	if m.err != nil {
		return m.err
	}
	answer := "say out of answers"
	if len(m.answers) > 0 {
		answer, m.answers = m.answers[0], m.answers[1:]
	}
	for len(answer) > 0 {
		n := min(3, len(answer))
		more(answer[:n])
		answer = answer[n:]
	}
	more("\n")
	return nil
}

func runLoop(t *testing.T, d *actDesktop, request string, answers ...string) (loopResult, *scriptedMind) {
	t.Helper()
	mind := &scriptedMind{answers: answers}
	l := &loop{blind: true, v: newActRuntime(d), mind: mind}
	res := l.do(t.Context(), request)
	l.idle.Wait()
	return res, mind
}

func TestLoopRunsLinesInOrderAndFinishesInOneAnswer(t *testing.T) {
	d := newActDesktop()
	res, mind := runLoop(t, d, "press the button and write hi", "click 192 223\nclick 190 480\ntype hi there\ndone Button pressed.")
	if res.Stopped != "" || res.Answer != "Button pressed." || res.Rounds != 1 || res.Inputs != 3 || res.First == 0 {
		t.Fatalf("%+v", res)
	}
	if len(d.events) != 3 || !strings.HasPrefix(d.events[0], "click left 1") || d.events[2] != "type hi there" {
		t.Fatal(d.events)
	}
	if mind.asked[0] != "Request: press the button and write hi" {
		t.Fatal(mind.asked)
	}
}

func TestLoopLooksAgainWhenAsked(t *testing.T) {
	d := newActDesktop()
	res, mind := runLoop(t, d, "write", "click 243 346\nlook", "type later\ndone Written.")
	if res.Rounds != 2 || res.Answer != "Written." || d.text != "later" || len(mind.asked) != 2 {
		t.Fatalf("%+v %v", res, mind.asked)
	}
}

// Small models like to report success without having done anything.
func TestLoopDoesNotBelieveDoneWithoutACommand(t *testing.T) {
	d := newActDesktop()
	res, mind := runLoop(t, d, "press the button", "done Button pressed.", "click 192 223\ndone Pressed.")
	if res.Rounds != 2 || !strings.HasPrefix(mind.asked[1], "Not done") || !d.pressed || res.Answer != "Pressed." {
		t.Fatalf("%+v %v", res, mind.asked)
	}
}

func TestLoopDoubtsDoneWhenNothingChanged(t *testing.T) {
	d := newActDesktop()
	d.deaf = true
	res, mind := runLoop(t, d, "press the button", "click 192 223\ndone Pressed.", "done It was pressed already.")
	if res.Rounds != 2 || !strings.HasPrefix(mind.asked[1], "Nothing visible changed") || len(d.events) != 1 || res.Stopped != "" {
		t.Fatalf("%+v %v %v", res, mind.asked, d.events)
	}
}

func TestLoopLetsTheModelSeeTheResult(t *testing.T) {
	d := newActDesktop()
	mind := &scriptedMind{answers: []string{"click 192 223\ndone Pressed.", "click 243 346\ntype hi\ndone All done.", "done Pressed and written."}}
	l := &loop{blind: true, v: newActRuntime(d), mind: mind, check: true}
	res := l.do(t.Context(), "press the button and write hi")
	l.idle.Wait()
	if res.Rounds != 3 || res.Answer != "Pressed and written." || d.text != "hi" || res.Stopped != "" || !strings.Contains(mind.asked[2], "carried out: click 192 223; click 243 346; type hi. ") || !strings.HasSuffix(mind.asked[2], "Request: press the button and write hi") {
		t.Fatalf("%+v %v", res, mind.asked)
	}
}

func TestLoopDoesNotGiveUpAtOnce(t *testing.T) {
	d := newActDesktop()
	res, mind := runLoop(t, d, "x", "fail I see no such button.", "click 192 223\nlook", "fail It is not there.")
	if res.Rounds != 3 || res.Stopped != "NOT_POSSIBLE" || res.Answer != "It is not there." || !strings.HasPrefix(mind.asked[1], "Do not give up") {
		t.Fatalf("%+v %v", res, mind.asked)
	}
}

func TestLoopAnswersQuestionsWithoutInput(t *testing.T) {
	d := newActDesktop()
	res, _ := runLoop(t, d, "how much is it", "say 1,250 dollars")
	if res.Answer != "1,250 dollars" || res.Inputs != 0 || res.Rounds != 1 || len(d.events) != 0 {
		t.Fatalf("%+v %v", res, d.events)
	}
}

func TestLoopStopsTheAnswerWhenATargetMoved(t *testing.T) {
	d := newActDesktop()
	mind := &scriptedMind{answers: []string{"click 192 223\ntype no\ndone Ok.", "say I stopped."}}
	v := newActRuntime(d)
	l := &loop{blind: true, v: v, mind: moving{mind, func() { d.noise++ }}}
	res := l.do(t.Context(), "x")
	l.idle.Wait()
	if len(d.events) != 0 || len(mind.asked) != 2 || !strings.HasPrefix(mind.asked[1], actSaidTarget) || res.Answer != "I stopped." {
		t.Fatalf("%+v %v %v", res, mind.asked, d.events)
	}
}

// moving changes the screen while the model is thinking.
type moving struct {
	loopMind
	change func()
}

func (m moving) Ask(ctx context.Context, image, text string, more func(string)) error {
	m.change()
	return m.loopMind.Ask(ctx, image, text, more)
}

func TestLoopNeverTurnsUnknownTextIntoInput(t *testing.T) {
	d := newActDesktop()
	res, mind := runLoop(t, d, "x", "I will click the button.\nclick 150 310\ndone", "say Sorry.")
	if len(d.events) != 0 || !strings.Contains(mind.asked[1], "not understood") || res.Answer != "Sorry." {
		t.Fatalf("%+v %v %v", res, mind.asked, d.events)
	}
	for _, line := range []string{"click 10", "click 1300 20", "click 10 730", "click a b", "scroll 1 2", "scroll 1 2 0", "key alt+tab", "key", "type", "open calc", "", "double"} {
		if got, err := parseLoopLine(line, "windows", image.Pt(1280, 720)); err == nil {
			t.Errorf("%q was accepted: %+v", line, got)
		}
	}
	for line, action := range map[string]string{"click 10 20": "click", "`double 1, 2`": "double_click", "KEY ctrl+a": "press", "ctrl+a": "press", "scroll 500 500 -400": "scroll", `type a\nb`: "type"} {
		got, err := parseLoopLine(line, "windows", image.Pt(1280, 720))
		if action == "click" && (got.step.X != 10.0/1.28 || got.step.Y != 20/0.72) {
			t.Errorf("%q: %+v", line, got)
		}
		if err != nil || got.step.Action != action || action == "type" && got.step.Text != "a\nb" {
			t.Errorf("%q: %+v %v", line, got, err)
		}
	}
}

func TestLoopStopsForThePersonAndTheOwner(t *testing.T) {
	d := newActDesktop()
	d.onEvent = func(string) { d.hand = computer.HandState{Keys: []int{65}} }
	res, mind := runLoop(t, d, "x", "click 243 346\ntype no\ndone Ok.")
	if res.Stopped != "USER_TOOK_CONTROL" || len(d.events) != 1 || len(mind.asked) != 1 {
		t.Fatalf("%+v %v", res, d.events)
	}
	d = newActDesktop()
	v := newActRuntime(d)
	blocked := false
	v.blocked = func() bool { return blocked }
	d.onEvent = func(string) { blocked = true }
	l := &loop{blind: true, v: v, mind: &scriptedMind{answers: []string{"click 243 346\ntype no\ndone Ok."}}}
	res = l.do(t.Context(), "x")
	l.idle.Wait()
	if res.Stopped == "" || len(d.events) != 1 {
		t.Fatalf("%+v %v", res, d.events)
	}
}

func TestLoopStaysInItsWindow(t *testing.T) {
	d := newActDesktop()
	d.onEvent = func(string) { d.window.PID, d.window.WindowID = 8, strings.Repeat("2", 32) }
	res, mind := runLoop(t, d, "x", "click 243 346\ntype no\ndone Ok.", "say Another window came up.")
	if len(d.events) != 1 || len(mind.asked) != 2 || res.Answer != "Another window came up." {
		t.Fatalf("%+v %v %v", res, mind.asked, d.events)
	}
	// A pinned loop does not even look at another window.
	d = newActDesktop()
	home := d.window.WindowID
	d.onEvent = func(string) { d.window.WindowID = strings.Repeat("2", 32) }
	mind = &scriptedMind{answers: []string{"click 243 346\ntype no\ndone Ok."}}
	l := &loop{blind: true, v: newActRuntime(d), mind: mind, pinned: home}
	res = l.do(t.Context(), "x")
	l.idle.Wait()
	if res.Stopped == "" || len(d.events) != 1 || len(mind.asked) != 1 {
		t.Fatalf("%+v %v", res, d.events)
	}
}

func TestLoopDoesExactRequestsWithoutTheModel(t *testing.T) {
	d := newActDesktop()
	res, mind := runLoop(t, d, "Scroll down.")
	if len(mind.asked) != 0 || res.Rounds != 0 || !slices.Equal(d.events, []string{"scroll 600"}) || res.Answer != "Sent" || d.captures != 0 {
		t.Fatalf("%+v %v", res, d.events)
	}
	for request, action := range map[string]string{"press ctrl+a": "press", "nhấn enter": "press", `type "hello"`: "type", `gõ "xin chào"`: "type", "cuộn xuống": "scroll"} {
		if s, ok := loopLocal(request, "windows"); !ok || s.Action != action {
			t.Errorf("%q: %+v %v", request, s, ok)
		}
	}
	for _, request := range []string{"press the button", "type my address", "scroll down to the prices", "press alt+tab", "send it"} {
		if s, ok := loopLocal(request, "windows"); ok {
			t.Errorf("%q must go to the model, got %+v", request, s)
		}
	}
}

func TestLoopReportsAModelThatFails(t *testing.T) {
	d := newActDesktop()
	l := &loop{blind: true, v: newActRuntime(d), mind: &scriptedMind{err: errors.New("out of quota")}}
	res := l.do(t.Context(), "x")
	if res.Stopped != "MODEL_FAILED" || res.Answer != "out of quota" || len(d.events) != 0 {
		t.Fatalf("%+v", res)
	}
}

// chatty goes on writing after its last command until it is cut off.
type chatty struct{ scriptedMind }

func (m *chatty) Ask(ctx context.Context, image, text string, more func(string)) error {
	last := len(m.answers) == 1
	if err := m.scriptedMind.Ask(ctx, image, text, more); err != nil || last {
		return err
	}
	<-ctx.Done()
	return ctx.Err()
}

func TestLoopCutsOffAnAnswerThatGoesOn(t *testing.T) {
	d := newActDesktop()
	mind := &chatty{scriptedMind{answers: []string{"click 243 346\nlook\nI will wait for the picture", "type hi\ndone Ok."}}}
	l := &loop{blind: true, v: newActRuntime(d), mind: mind}
	res := l.do(t.Context(), "x")
	l.idle.Wait()
	if res.Stopped != "" || res.Rounds != 2 || d.text != "hi" || !strings.HasPrefix(mind.asked[1], "These commands of yours were carried out: click 243 346.") {
		t.Fatalf("%+v %v", res, mind.asked)
	}
}

// hanging gives no answer the first times.
type hanging struct {
	scriptedMind
	times int
}

func (m *hanging) Ask(ctx context.Context, image, text string, more func(string)) error {
	if m.times > 0 {
		m.times--
		<-ctx.Done()
		return ctx.Err()
	}
	return m.scriptedMind.Ask(ctx, image, text, more)
}

func TestLoopAsksAgainWhenNoAnswerBegins(t *testing.T) {
	for times, stopped := range map[int]string{1: "", 3: "MODEL_FAILED"} {
		d := newActDesktop()
		l := &loop{blind: true, v: newActRuntime(d), mind: &hanging{scriptedMind{answers: []string{"click 192 223\ndone Pressed."}}, times}, stall: 30 * time.Millisecond}
		res := l.do(t.Context(), "press the button")
		l.idle.Wait()
		if res.Stopped != stopped || d.pressed != (stopped == "") {
			t.Fatalf("%d times: %+v %v", times, res, d.events)
		}
	}
}

func TestLoopDoesNotCheckForever(t *testing.T) {
	d := newActDesktop()
	again := "scroll 640 360 100\ndone Moved."
	mind := &scriptedMind{answers: slices.Repeat([]string{again}, 12)}
	l := &loop{blind: true, v: newActRuntime(d), mind: mind, check: true}
	res := l.do(t.Context(), "a bit further down")
	l.idle.Wait()
	if res.Rounds != loopChecks+1 || res.Answer != "Moved." || res.Stopped != "" {
		t.Fatalf("%+v %v", res, d.events)
	}
}

// A look at the result is enough. It need not be looked at twice.
func TestLoopBelievesDoneAboutAPicture(t *testing.T) {
	d := newActDesktop()
	mind := &scriptedMind{answers: []string{"click 192 223\nlook", "done Pressed."}}
	l := &loop{blind: true, v: newActRuntime(d), mind: mind, check: true}
	res := l.do(t.Context(), "press the button")
	l.idle.Wait()
	if res.Rounds != 2 || res.Answer != "Pressed." {
		t.Fatalf("%+v %v", res, mind.asked)
	}
}
