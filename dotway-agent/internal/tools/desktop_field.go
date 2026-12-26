package tools

import (
	"context"
	"errors"
	"image"
	"slices"
	"sync"
	"time"

	"dotway.dev/agent/internal/computer"
)

// Text can end up in the wrong field without any wrong command: the list of
// suggestions a browser opens below a field is a window of its own and covers
// the next field. It takes the click meant for that field, the keyboard stays
// where it was, and the next text follows the first one. Two checks prevent
// it: closeSuggestions before the click and fieldWatch before the text.

const (
	fieldPatience = 350 * time.Millisecond // programs report a new focus a moment later
	fieldRetry    = 25 * time.Millisecond
	fieldTries    = 8
	coverPatience = 400 * time.Millisecond
)

const actSaidField = "The click did not move the keyboard to another field, so the text was not typed. Something may have covered that place. Decide again from the new image."

var (
	errFieldKept = errors.New("the click did not move the keyboard to another field")
	errCovered   = errors.New("something opened over the place of the click")
)

// fieldPresses are the controls that usually leave the keyboard where it is.
var fieldPresses = []string{"button", "link", "menu_item", "check_box", "radio_button", "tab_item"}

// fieldWatch follows the keyboard from field to field.
type fieldWatch struct {
	prober   computer.ControlProber
	readable *sync.Map        // processes whose controls could be read, by PID
	typed    bool             // keys were sent since the last click
	field    computer.Control // had the keyboard before the last click
	held     bool             // this program reports the place of its fields
	click    *image.Point     // the last click, until keys follow it
	on       string           // the role of what was clicked
	taken    bool             // a list in front of the fields got that click
}

func (v *visionRuntime) newFieldWatch() fieldWatch {
	prober, _ := v.backend.(computer.ControlProber)
	return fieldWatch{prober: prober, readable: &v.readable}
}

// focused tells which control has the keyboard after a text. A browser starts
// to build its tree of controls with the first question and names only the page
// until it is there. A program that never names more is waited for once.
func (f *fieldWatch) focused(ctx context.Context) (computer.Control, error) {
	for try := 0; ; try++ {
		c, err := f.prober.FocusedControl(ctx)
		if err != nil {
			return c, err
		}
		_, known := f.readable.Load(c.PID)
		if known || c.Role != "document" && c.Role != "pane" && c.Role != "window" || try == fieldTries {
			f.readable.Store(c.PID, true)
			return c, nil
		}
		if err := sleepCtx(ctx, 2*fieldRetry); err != nil {
			return c, err
		}
	}
}

// fieldKeys tells whether a key changes the text of a field. The others may
// even be the way out of a field that keeps the keyboard.
func fieldKeys(chord computer.KeyChord) bool {
	switch chord.Key {
	case "escape", "tab", "up", "down", "left", "right", "pageup", "pagedown", "home", "end":
		return false
	}
	return len(chord.Key) < 2 || chord.Key[0] != 'f' || chord.Key[1] < '0' || chord.Key[1] > '9'
}

// before is called right before a click.
func (f *fieldWatch) before(ctx context.Context, p image.Point) computer.Control {
	if f.prober == nil {
		return computer.Control{}
	}
	if f.typed {
		f.typed = false
		field, err := f.focused(ctx)
		if f.field = field; err != nil {
			f.field = computer.Control{}
		} else if field.Role == "edit" && field.Bounds.Dx() >= 60 && field.Bounds.Dy() >= 14 {
			// Editors that draw their text themselves use a tiny hidden field.
			f.held = true
		}
	}
	under, err := f.prober.ControlAt(ctx, p)
	if err != nil {
		under = computer.Control{}
	}
	f.click, f.on = &p, under.Role
	return under
}

// ready is called before keys are sent. It fails when the last click was meant
// to choose another place for them and did not.
func (f *fieldWatch) ready(ctx context.Context) error {
	if f.prober == nil {
		return nil
	}
	click, taken := f.click, f.taken
	f.typed, f.click, f.taken = true, nil, false
	if click == nil {
		return nil
	}
	if taken {
		// Edge now names the suggestion as the control with the keyboard, but
		// the keys still go to the field below. So there is nothing to ask.
		return errFieldKept
	}
	for until := time.Now().Add(fieldPatience); ; {
		now, err := f.prober.FocusedControl(ctx)
		if err != nil || now.ID == "" {
			return ctx.Err()
		}
		if click.In(now.Bounds) {
			f.held = true
			return nil
		}
		if !f.held || f.field.ID == "" || now.ID != f.field.ID || slices.Contains(fieldPresses, f.on) {
			return nil
		}
		if time.Now().After(until) {
			return errFieldKept
		}
		if err := sleepCtx(ctx, fieldRetry); err != nil {
			return err
		}
	}
}

func (r *actRun) fieldReady(s actStep) *actStop {
	if s.Action == "press" && !fieldKeys(s.chord) {
		return nil
	}
	err := r.field.ready(r.ctx)
	if errors.Is(err, errFieldKept) {
		return &actStop{code: "FIELD_UNCHANGED", said: actSaidField}
	}
	if err != nil {
		return r.stopFor(err, false)
	}
	return nil
}

// covers tells whether hit is another window of the program in front, like a
// list that opened over it.
func covers(front, hit computer.Window) bool {
	return hit.WindowID != "" && front.WindowID != "" && hit.WindowID != front.WindowID && hit.PID == front.PID
}

// closeSuggestions closes a list that opened over the place p while text was
// typed. Escape goes to such a list and not to the program below, and it is
// sent only while the list is there.
func (r *actRun) closeSuggestions(front, hit computer.Window, p image.Point) error {
	keyer, ok := r.v.backend.(computer.Keyer)
	if !ok {
		return errCovered
	}
	ctx := computer.WithInputCheck(r.ctx, func(ctx context.Context, _ *image.Point) error {
		if r.v.computerUseBlocked() {
			return computer.ErrComputerUseDisabled
		}
		now, err := r.v.scopedForeground(ctx)
		if err != nil {
			return err
		}
		above, err := r.windowAt(p)
		if err != nil {
			return err
		}
		if now.WindowID != front.WindowID || above.WindowID != hit.WindowID {
			return errDesktopFocusChanged
		}
		return ctx.Err()
	})
	if err := keyer.Key(ctx, computer.KeyChord{Key: "escape"}); err != nil {
		if errors.Is(err, errDesktopFocusChanged) {
			return nil // it is gone or another one came, the caller looks again
		}
		return err
	}
	for until := time.Now().Add(coverPatience); time.Now().Before(until); {
		if now, err := r.windowAt(p); err == nil && now.WindowID != hit.WindowID {
			return nil
		}
		if err := sleepCtx(r.ctx, fieldRetry); err != nil {
			return err
		}
	}
	return errCovered
}
