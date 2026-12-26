package tools

import (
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
	listedName     = 80  // runes of a control
	listedText     = 160 // runes of a text
	pressPatience  = 5 * time.Second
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
			lines, numbered = append(lines, controlLine{c.Name, all[i]}), append(numbered, true)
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

// listControls reads the window in front, remembers the numbers and returns the
// list as text.
func (r *v2Run) listControls() (string, error) {
	all, err := r.namedLook(r.ctx, "")
	if err != nil {
		return "", err
	}
	lines, numbered := listable(all)
	list := &controlList{owner: r.actor(), generation: r.generation, windowID: r.scopeWin.WindowID}
	var out strings.Builder
	texts, moreControls, moreTexts := 0, 0, 0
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
		case texts < listedTexts:
			texts++
			fmt.Fprintf(&out, "- %s\n", oneLine(line.label, listedText))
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
	for until := time.Now().Add(1200 * time.Millisecond); ; {
		text, err := r.listControls()
		if err == nil {
			r.controls, r.controlsOld = text, false
			return nil
		}
		if !errors.Is(err, computer.ErrWindowChanging) && !errors.Is(err, computer.ErrSemanticStale) || time.Now().After(until) {
			return err
		}
		if sleepErr := sleepCtx(r.ctx, 100*time.Millisecond); sleepErr != nil {
			return err
		}
	}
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
