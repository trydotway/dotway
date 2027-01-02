package tools

import (
	"context"
	"errors"
	"fmt"
	"image"
	"slices"
	"strings"
	"time"

	"dotway.dev/agent/internal/computer"
)

// A click can name its target by the words on the screen instead of a place in
// a picture. The Agent looks for the words in the window in front, waits for
// them, and clicks only when exactly one control fits. So a caller can send the
// steps of several screens at once without having seen them.

const (
	namedPatience = 5 * time.Second
	namedRetry    = 40 * time.Millisecond
	namedUnsure   = 600 * time.Millisecond // two that fit can be one screen replacing another
	namedShown    = 8                      // candidates listed in an error
	namedSeen     = 40                     // controls listed instead of a missing one
)

var (
	errNameMissing = errors.New("no visible control has this text")
	errNameHidden  = fmt.Errorf("%w; one further up or down has it, so scroll first", errNameMissing)
	errNameTwice   = errors.New("several controls have this text")
	errNameCovered = errors.New("something else is in front of the control with this text")
)

// namedPressable are the controls people click; the others only show words.
var namedPressable = []string{"button", "link", "menu_item", "list_item", "tab_item", "check_box", "radio_button", "combo_box", "edit", "tree_item", "data_item"}

func parseNamedText(raw any, what string) (string, error) {
	text, ok := raw.(string)
	if !ok || plainLabel(text) == "" || !validSemanticLabel(text) || strings.ContainsRune(text, 0) {
		return "", fmt.Errorf("%s must be nonempty UTF-8 text of at most %d bytes", what, computer.SemanticMaxLabelBytes)
	}
	return text, nil
}

// plainLabel drops what a person would not say when naming a control.
func plainLabel(s string) string {
	return strings.TrimRight(strings.ToLower(strings.Join(strings.Fields(s), " ")), " :*…")
}

// pickNamed chooses the control a person would click who was told this text.
// Between two that fit equally it does not guess.
func pickNamed(found []computer.Control, text string) (computer.Control, error) {
	want := plainLabel(text)
	missing := errNameMissing
	var fits [5][]computer.Control // same words on a control or in a cell, words around it, same words elsewhere, words elsewhere
	for _, c := range found {
		label := plainLabel(c.Name)
		if !strings.Contains(label, want) {
			continue
		}
		if c.Hidden || c.Bounds.Empty() {
			missing = errNameHidden
			continue
		}
		rank := 0
		switch pressable := slices.Contains(namedPressable, c.Role); {
		case pressable && label != want:
			rank = 2
		case c.Role == "data_item" && label == want:
			rank = 1 // a time in a calendar, next to the button for this time
		case !pressable && label == want:
			rank = 3
		case !pressable:
			rank = 4
		}
		fits[rank] = append(fits[rank], c)
	}
	choice := innermost(fits[0])
	if len(choice) == 0 {
		choice = innermost(fits[1])
	}
	if len(choice) == 0 {
		// "Inbox" can be plain text that works like a link next to a button
		// "Inbox settings", so words elsewhere compete with words around.
		choice = innermost(append(fits[2], fits[3]...))
	}
	if len(choice) == 0 {
		choice = innermost(fits[4])
	}
	switch len(choice) {
	case 0:
		return computer.Control{}, missing
	case 1:
		return choice[0], nil
	}
	return computer.Control{}, fmt.Errorf("%w: %s", errNameTwice, namedList(choice, namedShown))
}

func namedList(list []computer.Control, most int) string {
	var out []string
	for _, c := range list[:min(len(list), most)] {
		p := middle(c.Bounds)
		out = append(out, fmt.Sprintf("%s %q at %d,%d", c.Role, oneLine(c.Name, listedName), p.X, p.Y))
	}
	return strings.Join(out, "; ")
}

// namedInSight lists what could be clicked instead, so that the caller can go on
// without asking for a look. The numbers work like those of any other list.
func (r *v2Run) namedInSight() string {
	ctx, cancel := context.WithTimeout(r.ctx, namedUnsure)
	defer cancel()
	all, err := r.namedLook(ctx, "")
	if err != nil {
		return ""
	}
	lines, numbered := listable(all)
	list := &controlList{owner: r.actor(), generation: r.generation, windowID: r.scopeWin.WindowID}
	var out []string
	for i, line := range lines {
		if numbered[i] && len(list.items) < namedSeen {
			list.items = append(list.items, line.raw)
			out = append(out, fmt.Sprintf("%d %s %q", len(list.items), line.raw.Role, oneLine(line.label, listedName)))
		}
	}
	r.v.controls = list
	return strings.Join(out, "; ")
}

// innermost drops a control that only wraps another one of the list, like the
// list item around a link.
func innermost(list []computer.Control) []computer.Control {
	var out []computer.Control
	for i, c := range list {
		if !slices.ContainsFunc(list, func(o computer.Control) bool {
			return o.Bounds != c.Bounds && o.Bounds.In(c.Bounds)
		}) && !slices.ContainsFunc(list[:i], func(o computer.Control) bool { return o.Bounds == c.Bounds }) {
			out = append(out, c)
		}
	}
	return out
}

// withLabels names the fields that a page left without a name after the words a
// person would take for their label: those just above or to the left.
func withLabels(all []computer.Control) []computer.Control {
	out := slices.Clone(all)
	for i, field := range out {
		if field.Hidden || field.Bounds.Empty() || plainLabel(field.Name) != "" || field.Role != "edit" && field.Role != "combo_box" {
			continue
		}
		b, nearest := field.Bounds, field.Bounds.Dy()*3/2
		for _, c := range all {
			if c.Role != "text" || c.Hidden || plainLabel(c.Name) == "" || len(c.Name) > computer.SemanticMaxLabelBytes {
				continue
			}
			l := c.Bounds
			above := l.Min.X < b.Max.X && b.Min.X < l.Max.X && l.Min.Y < b.Min.Y
			left := l.Min.Y < b.Max.Y && b.Min.Y < l.Max.Y && l.Min.X < b.Min.X
			gap := b.Min.Y - l.Max.Y
			if left {
				gap = (b.Min.X - l.Max.X) / 4 // labels in a column of their own stand farther off
			}
			if (above || left) && gap >= -4 && gap < nearest {
				out[i].Name, nearest = c.Name, gap
			}
		}
	}
	return out
}

// fieldOf finds the field without a name that belongs to these words.
func (r *v2Run) fieldOf(ctx context.Context, label computer.Control) (computer.Control, bool) {
	all, err := r.namedLook(ctx, "")
	if err != nil {
		return label, false
	}
	var fields []computer.Control
	for i, c := range withLabels(all) {
		if all[i].Name == "" && c.Name == label.Name {
			fields = append(fields, c)
		}
	}
	if len(fields) != 1 {
		return label, false
	}
	return fields[0], true
}

func middle(r image.Rectangle) image.Point {
	return image.Pt((r.Min.X+r.Max.X)/2, (r.Min.Y+r.Max.Y)/2)
}

// namedLook reads the controls with this text in the window in front.
func (r *v2Run) namedLook(ctx context.Context, text string) ([]computer.Control, error) {
	finder, ok := r.v.backend.(computer.ControlFinder)
	if !ok {
		return nil, fmt.Errorf("%w: controls cannot be found by their text on this desktop", computer.ErrUnavailable)
	}
	w, err := r.precheck()
	if err != nil {
		return nil, err
	}
	found, err := finder.ControlsNamed(ctx, w, plainLabel(text))
	if err != nil {
		return nil, err
	}
	view := r.v.desktopCaptureRect(ctx, w)
	for i := range found {
		found[i].Hidden = found[i].Hidden || !middle(found[i].Bounds).In(view)
	}
	return found, nil
}

// namedPassing are the reasons that can be gone at the next look.
var namedPassing = []error{errNameMissing, errNameTwice, errNameCovered, computer.ErrWindowChanging, computer.ErrSemanticStale}

// waitNamed repeats look until it succeeds or fails for a lasting reason.
func waitNamed(ctx context.Context, patience time.Duration, look func(context.Context) error) error {
	limit, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	var last error
	var unsure time.Time
	for {
		err := look(limit)
		if !errors.Is(err, errNameTwice) {
			unsure = time.Time{}
		} else if unsure.IsZero() {
			unsure = time.Now()
		} else if time.Since(unsure) > namedUnsure {
			return err
		}
		if slices.ContainsFunc(namedPassing, func(passing error) bool { return errors.Is(err, passing) }) {
			last = err
		} else if err == nil || limit.Err() == nil {
			return err
		}
		if sleepCtx(limit, namedRetry) != nil {
			if last == nil || ctx.Err() != nil {
				return limit.Err()
			}
			return last
		}
	}
}

// namedTarget waits for the control with this text and makes sure that a click
// in its middle reaches it.
func (r *v2Run) namedTarget(i int, a map[string]any) (computer.Control, error) {
	ms, _ := v2Int(a, "timeout_ms", int(namedPatience.Milliseconds()), 100, 30_000)
	prober, _ := r.v.backend.(computer.ControlProber)
	text, _ := a["text"].(string)
	pick := func(found []computer.Control) (computer.Control, error) { return pickNamed(found, text) }
	if number, _ := v2Int(a, "control", 0, 1, listedControls); number > 0 {
		want, err := r.numberedControl(number)
		if err != nil {
			return want, err
		}
		// The program compares letter by letter, so words with a line break or
		// several spaces in them are found only among all controls.
		if text = want.Name; strings.HasPrefix(text, "…") || len(text) > computer.SemanticMaxLabelBytes || !strings.Contains(strings.ToLower(text), plainLabel(text)) {
			text = ""
		}
		pick = func(found []computer.Control) (computer.Control, error) { return pickNumbered(found, want) }
	}
	var target computer.Control
	err := waitNamed(r.ctx, time.Duration(ms)*time.Millisecond, func(ctx context.Context) error {
		found, err := r.namedLook(ctx, text)
		if err != nil {
			return err
		}
		if target, err = pick(found); err != nil {
			return err
		}
		if r.keysFollow(i, a) && !slices.Contains(namedPressable, target.Role) {
			target, _ = r.fieldOf(ctx, target)
		}
		if err := r.closeOverNamed(ctx, middle(target.Bounds)); err != nil || prober == nil {
			return err
		}
		under, err := prober.ControlAt(ctx, middle(target.Bounds))
		if errors.Is(err, computer.ErrBehind) {
			return nil // of the program itself nothing is known to be in front
		}
		if err != nil {
			return err
		}
		if under.ID != target.ID && !under.Bounds.In(target.Bounds) &&
			(slices.Contains(namedPressable, target.Role) || !target.Bounds.In(under.Bounds)) &&
			!r.namedInFront(ctx, target, under) {
			return errNameCovered
		}
		return nil
	})
	return target, err
}

// namedInFront asks again when a program names another control at the place of
// the target. Browsers do so for menus and panels that nothing covers.
func (r *v2Run) namedInFront(ctx context.Context, target, under computer.Control) bool {
	judge, ok := r.v.backend.(computer.CoverJudge)
	if !ok {
		return false
	}
	front, err := judge.InFront(ctx, r.scopeWin, target, under, middle(target.Bounds))
	return err == nil && front
}

// closeOverNamed closes the suggestions that text of this batch opened over the
// place of the next click. Any other window over it is left alone.
func (r *v2Run) closeOverNamed(ctx context.Context, p image.Point) error {
	desktop, ok := r.v.backend.(computer.ScopeIdentityDesktop)
	if !ok || !r.typed {
		return nil
	}
	hit, err := desktop.WindowAt(ctx, p)
	if err != nil || !covers(r.scopeWin, hit) {
		return err
	}
	r.markEffect(r.cur)
	r.receipt(r.cur)["closed_suggestions"] = true
	act := actRun{v: r.v, ctx: r.ctx}
	if err := act.closeSuggestions(r.scopeWin, hit, p); errors.Is(err, errCovered) {
		return errNameCovered
	} else if err != nil {
		return err
	}
	return errNameCovered // gone, look again
}

// namedCode is the answer for a target that was not found. Nothing was sent.
func namedCode(err error) (string, bool) {
	switch {
	case errors.Is(err, errNameTwice):
		return "TEXT_AMBIGUOUS", true
	case errors.Is(err, errNameMissing):
		return "TEXT_NOT_FOUND", true
	case errors.Is(err, errNameCovered):
		return "TARGET_COVERED", true
	case errors.Is(err, errControlGone):
		return "CONTROL_GONE", true
	}
	return "", false
}

// namedVisible tells whether these words can be read in the window in front.
func (r *v2Run) namedVisible(ctx context.Context, text string) error {
	found, err := r.namedLook(ctx, text)
	if err != nil {
		return err
	}
	missing := errNameMissing
	for _, c := range found {
		if strings.Contains(plainLabel(c.Name), plainLabel(text)) {
			if !c.Hidden && !c.Bounds.Empty() {
				return nil
			}
			missing = errNameHidden
		}
	}
	return missing
}

// clickNamed finds the target of a click by its text. It reports false after it
// stopped the batch, before any input.
func (r *v2Run) clickNamed(i int, a map[string]any, started time.Time) (image.Point, bool) {
	target, err := r.namedTarget(i, a)
	if code, ok := namedCode(err); ok {
		if errors.Is(err, errNameMissing) || errors.Is(err, errControlGone) {
			if seen := r.namedInSight(); seen != "" {
				err = fmt.Errorf("%w. In sight, with numbers for control: %s", err, seen)
			}
		}
		r.stop(i, phaseBlocked, "blocked", code, err, started)
		return image.Point{}, false
	}
	if err != nil {
		return image.Point{}, r.blockedFromPrecheck(i, err, started, false)
	}
	p := middle(target.Bounds)
	r.named = target
	rec := r.receipt(i)
	rec["target"] = map[string]any{"role": target.Role, "name": oneLine(target.Name, 2*listedName), "bounds": computer.BoundsOf(target.Bounds)}
	rec["screen_point"] = []int{p.X, p.Y}
	if !r.settleDeferred {
		r.ensureBaseline(a) // the window may have changed while it was waited for
	}
	return p, true
}

// namedClick is a click or a press on a control that is named by its words or by
// its number, not by a place.
func namedClick(a map[string]any) bool {
	_, named := a["text"]
	_, numbered := a["control"]
	return (a["type"] == "click" || a["type"] == "press") && (named || numbered)
}

// waitsForText tells whether a step waits by itself until its words are there.
func waitsForText(a map[string]any) bool {
	condition, _ := a["condition"].(map[string]any)
	return namedClick(a) || a["type"] == "wait_for" && condition["text_visible"] != nil
}

// namedFocus waits until the keyboard is in the field that was just clicked.
// That is the whole effect of such a click, so no picture has to stand still.
func (r *v2Run) namedFocus(target computer.Control) bool {
	prober, ok := r.v.backend.(computer.ControlProber)
	if !ok || target.Role != "edit" {
		return false
	}
	for until := time.Now().Add(fieldPatience); time.Now().Before(until); {
		now, err := prober.FocusedControl(r.ctx)
		if err != nil {
			return false
		}
		if now.ID == target.ID {
			return true
		}
		if sleepCtx(r.ctx, fieldRetry/2) != nil {
			return false
		}
	}
	return false
}
