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

// A look can be a list instead of a picture: the controls in sight, each with a
// number, and the words between them in the order of the page. It costs a
// fraction of a picture and a click by number cannot miss. Freefall
// (https://github.com/walidboulanouar/freefall, MIT, see
// third_party/Freefall-LICENSE) gives its model such a list.

const (
	listedControls = 120
	listedTexts    = 60
	listedName     = 80   // runes of a control
	listedText     = 400  // runes of a text
	listedWords    = 6000 // runes of all texts together
	pressPatience  = 5 * time.Second
	listPatience   = 1200 * time.Millisecond

	partMargin = 24 // screen pixels around a control that is looked at
	partWidth  = 480
	partHeight = 240
)

// controlList is the last list of one caller. Its numbers stay valid while the
// control exists in the same window.
type controlList struct {
	owner      desktopActor
	generation uint64
	windowID   string
	items      []computer.Control // as the accessibility service names them
}

var errControlGone = errors.New("the control with this number is not there any more, so nothing was sent; look at the list again")

func needsControls(o observeSpec) bool { return o.Mode == "controls" }

// oneLine makes a label fit for the list.
func oneLine(s string, most int) string {
	runes := []rune(strings.Join(strings.Fields(s), " "))
	if len(runes) > most {
		runes = append(runes[:most-1], '…')
	}
	return string(runes)
}

type controlLine struct {
	label string
	raw   computer.Control
}

// listable returns what a person can press and, with number false, the words
// that are not on such a control.
func listable(all []computer.Control) (lines []controlLine, numbered []bool) {
	labels := withLabels(all)
	seen := make(map[image.Rectangle]bool)
	var pressable []computer.Control
	for _, c := range labels {
		if !c.Hidden && !c.Bounds.Empty() && slices.Contains(namedPressable, c.Role) && (c.Role == "edit" || plainLabel(c.Name) != "") {
			pressable = append(pressable, c)
		}
	}
	keep := make(map[string]bool)
	for _, c := range innermost(pressable) {
		keep[c.ID] = true
	}
	for i, c := range labels {
		switch {
		case c.Hidden || c.Bounds.Empty():
		case keep[c.ID] && !seen[c.Bounds]:
			seen[c.Bounds] = true
			lines, numbered = append(lines, controlLine{wordsOn(c, labels), all[i]}), append(numbered, true)
		case c.Role == "text" && plainLabel(c.Name) != "":
			if slices.ContainsFunc(pressable, func(p computer.Control) bool {
				return c.Bounds.In(p.Bounds) && strings.Contains(plainLabel(p.Name), plainLabel(c.Name))
			}) || len(lines) > 0 && lines[len(lines)-1].label == c.Name {
				continue
			}
			lines, numbered = append(lines, controlLine{c.Name, c}), append(numbered, false)
		}
	}
	return lines, numbered
}

// wordsOn is the label of a control for the list. The label of a link around a
// whole article begins with the description of its picture, so the headline fell
// off at the end. The words in sight on the control say it better.
func wordsOn(c computer.Control, all []computer.Control) string {
	if len([]rune(oneLine(c.Name, 2*listedName))) <= listedName {
		return c.Name
	}
	name, last := plainLabel(c.Name), ""
	var words []string
	for _, t := range all {
		label := plainLabel(t.Name)
		if t.Role == "text" && !t.Hidden && !t.Bounds.Empty() && label != "" && label != last && t.Bounds.In(c.Bounds) && strings.Contains(name, label) {
			words, last = append(words, t.Name), label
		}
	}
	if len(words) == 0 {
		return c.Name
	}
	return strings.Join(words, " · ")
}

// webBrowsers build the tree of a page only after the first question for it.
var webBrowsers = []string{"msedge.exe", "chrome.exe", "brave.exe", "ego.exe", "vivaldi.exe", "opera.exe", "firefox.exe"}

// pageMissing tells whether the list has the browser around a page and nothing of
// the page itself yet.
func pageMissing(process string, all []computer.Control) bool {
	page := false
	for _, c := range all {
		if c.Role != "document" || c.Hidden || c.Bounds.Empty() {
			continue
		}
		page = true
		if slices.ContainsFunc(all, func(o computer.Control) bool {
			return o.ID != c.ID && o.Role != "document" && !o.Bounds.Empty() && o.Bounds.In(c.Bounds) && plainLabel(o.Name) != ""
		}) {
			return false
		}
	}
	return page || slices.Contains(webBrowsers, strings.ToLower(process))
}

var errPageMissing = errors.New("the page has not named its controls yet")

// listControls reads the window in front, remembers the numbers and returns the
// list as text.
func (r *v2Run) listControls(pageCanWait bool) (string, error) {
	all, err := r.namedLook(r.ctx, "")
	if err != nil {
		return "", err
	}
	if pageCanWait && pageMissing(r.scopeWin.ProcessName, all) {
		return "", errPageMissing
	}
	lines, numbered := listable(all)
	list := &controlList{owner: r.actor(), generation: r.generation, windowID: r.scopeWin.WindowID}
	var out strings.Builder
	texts, words, moreControls, moreTexts := 0, 0, 0, 0
	for i, line := range lines {
		switch {
		case numbered[i] && len(list.items) < listedControls:
			list.items = append(list.items, line.raw)
			name := oneLine(line.label, listedName)
			if name == "" {
				name = "(no name)"
			}
			fmt.Fprintf(&out, "%d %s %s\n", len(list.items), line.raw.Role, name)
		case numbered[i]:
			moreControls++
		case texts < listedTexts && words < listedWords:
			texts++
			text := oneLine(line.label, listedText)
			words += len([]rune(text))
			fmt.Fprintf(&out, "- %s\n", text)
		default:
			moreTexts++
		}
	}
	if moreControls+moreTexts > 0 {
		fmt.Fprintf(&out, "(%d more controls and %d more texts in sight are not listed: click by text, or look at a picture)\n", moreControls, moreTexts)
	}
	if len(lines) == 0 {
		out.WriteString("(this window names no controls: look at a picture)\n")
	}
	r.v.controls = list
	return strings.TrimSuffix(out.String(), "\n"), nil
}

// observeControls is listControls for a window that may still be changing.
func (r *v2Run) observeControls() error {
	for until := time.Now().Add(listPatience); ; {
		text, err := r.listControls(time.Now().Before(until))
		if err == nil {
			r.controls, r.controlsOld = text, false
			return nil
		}
		if errors.Is(err, errPageMissing) {
			// the next look may find it, the last one takes what there is
		} else if !errors.Is(err, computer.ErrWindowChanging) && !errors.Is(err, computer.ErrSemanticStale) || time.Now().After(until) {
			return err
		}
		if sleepErr := sleepCtx(r.ctx, 100*time.Millisecond); sleepErr != nil {
			return err
		}
	}
}

// addControls puts the list next to a picture. The picture is what was asked for,
// so a window that names no controls, or answers late, costs only the list.
func (r *v2Run) addControls() {
	whole := r.ctx
	ctx, cancel := context.WithTimeout(whole, listPatience+400*time.Millisecond)
	defer cancel()
	r.ctx = ctx
	err := r.observeControls()
	r.ctx, r.controlsCode = whole, ""
	if err != nil {
		r.controls, r.controlsCode = "", desktopScopeCode(err, "OBSERVATION_FAILED")
	}
}

// partRect is the part of the window that a look at region means, in screen
// pixels. Nothing outside the window comes into the picture that way.
func (r *v2Run) partRect(spec observeSpec, w computer.Window) (image.Rectangle, error) {
	view := r.v.desktopCaptureRect(r.ctx, w)
	switch {
	case spec.Image:
		rec := r.v.space
		if rec == nil || rec.space == nil || rec.scope != r.scope || rec.window != w.Bounds ||
			r.v.scoped(r.ctx) && (rec.generation != r.generation || rec.owner != r.actor() || rec.windowID != w.WindowID) {
			return image.Rectangle{}, errStaleImageFrame
		}
		from, ok := rec.space.toScreen(spec.Region.Min)
		to, also := rec.space.toScreen(spec.Region.Max.Sub(image.Pt(1, 1)))
		if !ok || !also {
			return image.Rectangle{}, errors.New("this part is outside the last picture")
		}
		return image.Rectangle{Min: from, Max: to.Add(image.Pt(1, 1))}.Intersect(view), nil
	case spec.Control > 0 || spec.Text != "":
		var c computer.Control
		err := waitNamed(r.ctx, namedPatience, func(ctx context.Context) error {
			found, err := r.namedLook(ctx, "")
			if err != nil {
				return err
			}
			if spec.Control == 0 {
				c, err = pickNamed(found, spec.Text)
				return err
			}
			want, err := r.numberedControl(spec.Control)
			if err == nil {
				c, err = pickNumbered(found, want)
			}
			return err
		})
		if err != nil {
			return image.Rectangle{}, err
		}
		return partAround(c.Bounds, view), nil
	}
	return spec.Region, nil
}

// partAround leaves some room around a control, so that a small one comes with
// what stands next to it.
func partAround(b, view image.Rectangle) image.Rectangle {
	b = b.Inset(-partMargin)
	if short := partWidth - b.Dx(); short > 0 {
		b.Min.X, b.Max.X = b.Min.X-short/2, b.Max.X+short/2
	}
	if short := partHeight - b.Dy(); short > 0 {
		b.Min.Y, b.Max.Y = b.Min.Y-short/2, b.Max.Y+short/2
	}
	return b.Intersect(view)
}

// numberedControl returns the control a step names by its number.
func (r *v2Run) numberedControl(n int) (computer.Control, error) {
	list := r.v.controls
	if list == nil || list.owner != r.actor() || list.generation != r.generation || list.windowID == "" ||
		list.windowID != r.scopeWin.WindowID || n < 1 || n > len(list.items) {
		return computer.Control{}, errControlGone
	}
	return list.items[n-1], nil
}

// pickNumbered finds the same control again. A number never turns into another
// control that took its place.
func pickNumbered(found []computer.Control, want computer.Control) (computer.Control, error) {
	for _, c := range found {
		if c.ID != want.ID || c.Role != want.Role || c.Name != want.Name {
			continue
		}
		if c.Hidden || c.Bounds.Empty() {
			return c, errNameHidden
		}
		return c, nil
	}
	return computer.Control{}, errControlGone
}

// dispatchPress presses a control through the accessibility service. The
// pointer stays where the person left it.
func (r *v2Run) dispatchPress(i int, a map[string]any, started time.Time) bool {
	if _, ok := r.clickNamed(i, a, started); !ok {
		return false
	}
	presser, ok := r.v.backend.(computer.ControlPresser)
	if !ok {
		r.stop(i, phaseBlocked, "blocked", "UNAVAILABLE", errors.New("this desktop cannot press without the pointer; use click"), started)
		return false
	}
	w, err := r.precheck()
	if err != nil {
		return r.blockedFromPrecheck(i, err, started, false)
	}
	r.v.invalidateInputFrame()
	how, err := presser.PressControl(r.v.inputContext(r.ctx, w), w, r.named)
	switch {
	case errors.Is(err, computer.ErrNoPress):
		r.stop(i, phaseBlocked, "blocked", "NO_PRESS_ACTION", err, started)
		return false
	case errors.Is(err, computer.ErrInputNotSent), errors.Is(err, computer.ErrSemanticStale):
		return r.blockedFromPrecheck(i, err, started, false)
	case err != nil:
		r.markDispatched(i)
		r.stop(i, phaseUnknown, "outcome_unknown", desktopScopeCode(err, ctxCode(err)), err, started)
		return false
	}
	r.markDispatched(i)
	r.receipt(i)["pressed"] = how
	return true
}
