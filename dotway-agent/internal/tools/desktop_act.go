package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/contracts"
)

// desktop.act (Spec 014) works like the desktop tool of OpenSky
// (https://github.com/saadkamal/opensky, MIT, see third_party/OpenSky-LICENSE).

// desktopActEnabled keeps the tool off until the Gateway knows it. An older
// Gateway would store its arguments and pictures like an ordinary tool call.
func desktopActEnabled() bool { return os.Getenv("DOTWAY_DESKTOP_ACT") == "1" }

const actMaxText = 5000

type actStep struct {
	Action, Effect, Text, Ref string
	X, Y, W, H                float64
	At                        bool // has a position
	DY                        int
	chord                     computer.KeyChord
}

func (s actStep) click() bool   { return strings.Contains(s.Action, "click") }
func (s actStep) pointer() bool { return s.click() || s.Action == "scroll" }
func (s actStep) keys() bool    { return s.Action == "type" || s.Action == "press" }

var actPresentation = []string{"label", "box", "line", "copy_region", "record"}

var actFields = map[string][]string{
	"open": {"text"}, "press": {"text"}, "type": {"text"}, "wait": {},
	"move": {"x", "y"}, "click": {"x", "y"}, "double_click": {"x", "y"}, "right_click": {"x", "y"},
	"scroll": {"dy", "x", "y"}, "zoom": {"x", "y", "w", "h"}, "click_control": {"ref"},
}

var actRef = regexp.MustCompile(`^c[0-9a-f]{12}-[1-9][0-9]?$`)

func actNumber(raw any) (float64, bool) {
	var n float64
	switch value := raw.(type) {
	case float64:
		n = value
	case int:
		n = float64(value)
	case json.Number:
		parsed, err := value.Float64()
		if err != nil {
			return 0, false
		}
		n = parsed
	default:
		return 0, false
	}
	return n, !math.IsNaN(n) && !math.IsInf(n, 0)
}

func parseActStep(raw any, platform string) (actStep, error) {
	var s actStep
	fields, ok := raw.(map[string]any)
	if !ok {
		return s, errors.New("must be an object")
	}
	s.Action, _ = fields["action"].(string)
	if slices.Contains(actPresentation, s.Action) {
		return s, fmt.Errorf("%s is not available through Dotway", s.Action)
	}
	allowed, ok := actFields[s.Action]
	if !ok {
		return s, errors.New("action must be one of " + strings.Join(contracts.DesktopActActions, ", "))
	}
	s.Effect, _ = fields["effect"].(string)
	if !slices.Contains(contracts.DesktopActEffects, s.Effect) {
		return s, errors.New("effect must be one of " + strings.Join(contracts.DesktopActEffects, ", "))
	}
	for name := range fields {
		if name != "action" && name != "effect" && !slices.Contains(allowed, name) {
			return s, fmt.Errorf("%q does not belong to %s", name, s.Action)
		}
	}
	numbers := map[string]*float64{"x": &s.X, "y": &s.Y, "w": &s.W, "h": &s.H}
	given := 0
	for name, target := range numbers {
		value, present := fields[name]
		if !present {
			continue
		}
		n, ok := actNumber(value)
		if !ok || n < 0 || n > 1000 {
			return s, fmt.Errorf("%s must be a number from 0 to 1000", name)
		}
		*target = n
		given++
	}
	_, hasX := fields["x"]
	_, hasY := fields["y"]
	s.At = hasX && hasY
	switch s.Action {
	case "move", "click", "double_click", "right_click":
		if !s.At {
			return s, fmt.Errorf("%s needs x and y", s.Action)
		}
	case "scroll":
		dy, ok := actNumber(fields["dy"])
		if !ok || dy != math.Trunc(dy) || dy == 0 || math.Abs(dy) > 3000 {
			return s, errors.New("dy must be a whole number from -3000 to 3000, not 0")
		}
		s.DY = int(dy)
		if hasX != hasY {
			return s, errors.New("scroll needs both x and y, or neither")
		}
	case "zoom":
		box := actArea{s.X, s.Y, s.W, s.H}
		if given != 4 || box.X != math.Trunc(box.X) || box.Y != math.Trunc(box.Y) || box.W != math.Trunc(box.W) || box.H != math.Trunc(box.H) ||
			box.W < 10 || box.H < 10 || box.W > 500 || box.H > 500 || box.X+box.W > 1000 || box.Y+box.H > 1000 {
			return s, errors.New("zoom needs whole numbers x, y, w and h with w and h from 10 to 500, inside the screen")
		}
		if s.Effect != "none" {
			return s, errors.New("zoom only reads the screen, so effect must be none")
		}
	case "click_control":
		s.Ref, _ = fields["ref"].(string)
		if !actRef.MatchString(s.Ref) {
			return s, errors.New("ref must be copied from the latest list of controls")
		}
	case "open", "press", "type":
		s.Text, _ = fields["text"].(string)
		if s.Text == "" || !utf8.ValidString(s.Text) || strings.ContainsRune(s.Text, 0) || utf8.RuneCountInString(s.Text) > actMaxText {
			return s, fmt.Errorf("%s needs text of 1 to %d characters", s.Action, actMaxText)
		}
	}
	if s.Action == "open" && (len(s.Text) > 128 || strings.ContainsAny(s.Text, `/\:`)) {
		return s, errors.New("open needs the name of an installed application, not a path or link")
	}
	if s.Action == "press" {
		chord, err := parseActChord(s.Text, platform)
		if err != nil {
			return s, err
		}
		s.chord = chord
	}
	return s, nil
}

var actKeyNames = strings.NewReplacer("arrow up", "up", "arrow down", "down", "arrow left", "left", "arrow right", "right",
	"arrow_up", "up", "arrow_down", "down", "arrow_left", "left", "arrow_right", "right",
	"page up", "pageup", "page down", "pagedown", "page_up", "pageup", "page_down", "pagedown", "space bar", "space")

// parseActChord accepts the names of OpenSky: primary is Cmd on a Mac and
// Ctrl elsewhere. Chords that leave the application for the shell stay refused.
func parseActChord(text, platform string) (computer.KeyChord, error) {
	primary := "ctrl"
	if platform == "darwin" {
		primary = "meta"
	}
	parts := strings.Split(actKeyNames.Replace(strings.ToLower(strings.TrimSpace(text))), "+")
	for i, part := range parts {
		switch part = strings.TrimSpace(part); part {
		case "primary", "cmd", "command":
			part = primary
		case "gui", "os", "windows":
			part = "meta"
		case "opt":
			part = "alt"
		case "minus", "dash", "hyphen":
			part = "minus"
		}
		parts[i] = part
	}
	chord, err := computer.ParseKeyChord(strings.Join(parts, "+"))
	if err != nil {
		return chord, fmt.Errorf("press takes one key or chord such as down, enter or primary+l: %w", err)
	}
	meta := chord.Mods&computer.ModMeta != 0
	switch {
	case meta && (platform != "darwin" || chord.Key == "tab" || chord.Key == "space"),
		chord.Mods&computer.ModAlt != 0 && (chord.Key == "tab" || chord.Key == "escape"),
		chord.Mods&computer.ModCtrl != 0 && chord.Key == "escape":
		return chord, errors.New("that shortcut belongs to the system, not to the application")
	}
	return chord, nil
}

// parseDesktopAct checks the whole call before the first input.
func parseDesktopAct(args map[string]any) (steps []actStep, controls bool, err error) {
	for name, value := range args {
		switch name {
		case "steps":
		case "controls":
			var ok bool
			if controls, ok = value.(bool); !ok {
				return nil, false, errors.New("controls must be true or false")
			}
		default:
			return nil, false, fmt.Errorf("unexpected argument %q", name)
		}
	}
	raw, present := args["steps"]
	if !present || raw == nil {
		return nil, controls, nil
	}
	list, ok := raw.([]any)
	if !ok || len(list) > contracts.DesktopActMaxSteps {
		return nil, false, fmt.Errorf("steps must be a list of at most %d steps", contracts.DesktopActMaxSteps)
	}
	for i, item := range list {
		step, err := parseActStep(item, runtime.GOOS)
		if err != nil {
			return nil, false, fmt.Errorf("step %d: %w. No input sent", i+1, err)
		}
		if (step.Action == "zoom" || step.Action == "click_control") && len(list) != 1 {
			return nil, false, fmt.Errorf("step %d: %s must be the only step in its call. No input sent", i+1, step.Action)
		}
		steps = append(steps, step)
	}
	return steps, controls, nil
}

// actNeedsReview mirrors the steps whose target must have settled before the
// next one: every click, typing, and keys that do more than navigate.
var actSafeKey = regexp.MustCompile(`^(?:tab|shift\+tab|escape|left|right|up|down|home|end|pageup|pagedown|(?:ctrl|meta)\+(?:[lfta1-9]|equal|minus)|ctrl\+(?:shift\+)?tab)$`)

func actNeedsReview(s actStep) bool {
	return s.click() || s.Action == "type" || s.Action == "press" && !actSafeKey.MatchString(s.chord.String())
}

// Control names come from other applications. Leave out what could be private.
var (
	actPrivateName = regexp.MustCompile(`(?i)\b(?:sk-|gh[pousr]_|xox[baprs]-|bearer\b|otp\b)|@|://|www\.|\b(?:password|passcode|secret|token|api[ _-]?key|verification code)\b|[\w-]{26}|(?:\d[ -]?){6}`)
	actControlChar = regexp.MustCompile(`[\p{Cc}\p{Cf}]`)
)

func actCleanName(name string) string {
	if utf8.RuneCountInString(name) > 96 || actControlChar.MatchString(name) || actPrivateName.MatchString(name) {
		return ""
	}
	return strings.Join(strings.Fields(name), " ")
}
