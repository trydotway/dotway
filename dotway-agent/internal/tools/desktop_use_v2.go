package tools

import (
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"dotway.dev/agent/internal/computer"
)

// Receipt phases of desktop_use contract v2 (contracts/desktop-use-v2.md).
const (
	phaseBlocked     = "blocked_before_send"
	phaseDispatched  = "dispatched"
	phaseFocusMoved  = "dispatched_focus_moved"
	phaseSettled     = "settled"
	phaseVerified    = "verified"
	phaseVerifyFail  = "verify_failed"
	phaseUnknown     = "outcome_unknown"
	phaseSkipped     = "skipped"
	phaseCompleted   = "completed"
	v2MaxActions     = 16
	v2DefaultMaxEdge = 1280 // W12 LLM profile; benchmark-tuned, downscale only, never upscale
	// JPEG costs a fraction of the time of the pure Go WebP encoder on every
	// call, for a larger picture (Spec014 OD-014-02). Only desktop_use: the
	// screen_capture tools and the watcher keep WebP 75.
	v2DefaultFormat = "jpeg"
)

type observeSpec struct {
	Mode     string
	MaxEdge  int
	Format   string
	Region   image.Rectangle
	Auto     desktopAutoPolicy
	Controls bool // the numbered list comes with the picture
	// A part of the window can be named by a place in the last picture, by a
	// number of the last list or by words, see partRect.
	Image   bool
	Control int
	Text    string
}

// spaceRecord remembers the geometry of the latest v2 observation so later
// actions can use image-space coordinates.
type spaceRecord struct {
	space      *coordinateSpace
	scope      string
	window     computer.Bounds
	windowID   string
	owner      desktopActor
	generation uint64
	hash       string
	regionHash string
	observe    observeSpec
}

type v2Options struct {
	timeout        time.Duration
	settle         settleOptions
	observe        observeSpec
	expectedScope  string
	expectedWindow *computer.Window
	expectedEpoch  *int
}

var v2Fields = map[string]map[string]bool{
	"activate": {"type": true, "app": true, "window_id": true, "scope_id": true, "settle": true, "verify": true},
	"open":     {"type": true, "app": true, "expect_title": true, "settle": true, "verify": true},
	"key":      {"type": true, "keys": true, "repeat": true, "platform_shortcuts": true, "scope_id": true, "settle": true, "verify": true},
	"type":     {"type": true, "text": true, "newline": true, "tab": true, "commit": true, "scope_id": true, "settle": true, "verify": true},
	"press":    {"type": true, "text": true, "control": true, "timeout_ms": true, "scope_id": true, "settle": true, "verify": true},
	"click":    {"type": true, "text": true, "control": true, "timeout_ms": true, "x": true, "y": true, "space": true, "button": true, "count": true, "modifiers": true, "scope_id": true, "settle": true, "verify": true},
	"move":     {"type": true, "x": true, "y": true, "space": true, "scope_id": true, "settle": true, "verify": true},
	"scroll":   {"type": true, "x": true, "y": true, "dx": true, "dy": true, "space": true, "scope_id": true, "settle": true, "verify": true},
	"drag":     {"type": true, "from": true, "to": true, "space": true, "steps": true, "hold_ms": true, "scope_id": true, "settle": true, "verify": true},
	"wait_for": {"type": true, "condition": true, "timeout_ms": true, "scope_id": true},
	"observe":  {"type": true, "mode": true, "controls": true, "control": true, "text": true, "space": true, "max_edge": true, "format": true, "region": true, "deadline_ms": true, "target_bytes": true, "readability": true, "scope_id": true},
	"verify":   {"type": true, "condition": true, "scope_id": true},
	"invoke":   {"type": true, "element_ref": true, "scope_id": true, "settle": true, "verify": true},
	// list_windows is passive: it reports top-level windows so a caller can
	// activate an exact window_id instead of guessing from process lists.
	"list_windows": {"type": true, "scope_id": true},
	// background chooses the window that the batch works in behind the one in
	// front; move_window and stroke work in both cases.
	// session is always alone in its batch, see desktop_session.go.
	"session":     {"type": true},
	"background":  {"type": true, "app": true, "title": true, "window_id": true},
	"stroke":      {"type": true, "points": true, "space": true, "scope_id": true, "settle": true, "verify": true},
	"move_window": {"type": true, "display": true, "at": true, "size": true, "scope_id": true, "settle": true, "verify": true},
}

// v2TypeList names every contract-2 action type for error messages, so the
// message can never drift from what the validator accepts.
func v2TypeList() string {
	kinds := make([]string, 0, len(v2Fields))
	for kind := range v2Fields {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	return strings.Join(kinds, ", ")
}

// minDragDistance is the shortest drag, in screen pixels, that applications
// reliably treat as a drag. Shorter drags are still sent but are flagged.
const minDragDistance = 24

var v2Mutating = map[string]bool{"activate": true, "open": true, "key": true, "type": true, "click": true, "move": true, "scroll": true, "drag": true, "invoke": true, "press": true, "stroke": true, "move_window": true}

func v2String(m map[string]any, key string, def string, allowed ...string) (string, error) {
	raw, ok := m[key]
	if !ok {
		return def, nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("%s must be a string", key)
	}
	if len(allowed) > 0 {
		for _, a := range allowed {
			if s == a {
				return s, nil
			}
		}
		return "", fmt.Errorf("%s must be one of %s", key, strings.Join(allowed, ", "))
	}
	return s, nil
}

func v2Int(m map[string]any, key string, def, lo, hi int) (int, error) {
	if _, ok := m[key]; !ok {
		return def, nil
	}
	n, err := desktopInteger(m, key)
	if err != nil || n < lo || n > hi {
		return 0, fmt.Errorf("%s must be an integer from %d through %d", key, lo, hi)
	}
	return n, nil
}

func parseSettle(raw any, def settleOptions) (settleOptions, error) {
	if raw == nil {
		return def, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return def, errors.New("settle must be an object")
	}
	for k := range m {
		if k != "min_ms" && k != "stable_ms" && k != "timeout_ms" {
			return def, fmt.Errorf("unexpected settle field %q", k)
		}
	}
	out := def
	for key, dst := range map[string]*time.Duration{"min_ms": &out.Min, "stable_ms": &out.Stable, "timeout_ms": &out.Timeout} {
		ms, err := v2Int(m, key, int(dst.Milliseconds()), 0, 10_000)
		if err != nil {
			return def, err
		}
		*dst = time.Duration(ms) * time.Millisecond
	}
	return out, nil
}

func parseRegion(raw any) (image.Rectangle, error) {
	m, ok := raw.(map[string]any)
	if !ok {
		return image.Rectangle{}, errors.New("region must be an object with x, y, width, height")
	}
	vals := map[string]int{}
	for _, k := range []string{"x", "y", "width", "height"} {
		n, err := desktopInteger(m, k)
		if err != nil {
			return image.Rectangle{}, fmt.Errorf("region.%s: %w", k, err)
		}
		vals[k] = n
	}
	if len(m) != 4 || vals["width"] < 1 || vals["height"] < 1 || int64(vals["width"])*int64(vals["height"]) > computer.MaxCapturePixels {
		return image.Rectangle{}, errors.New("region must contain only x, y and a positive width and height within capture limits")
	}
	return image.Rect(vals["x"], vals["y"], vals["x"]+vals["width"], vals["y"]+vals["height"]), nil
}

func parseObserve(m map[string]any) (observeSpec, error) {
	spec := observeSpec{}
	var err error
	if spec.Mode, err = v2String(m, "mode", "window", "none", "controls", "thumb", "region", "window", "full", "delta"); err != nil {
		return spec, err
	}
	defEdge := v2DefaultMaxEdge
	if spec.Mode == "thumb" {
		defEdge = 320
	}
	if spec.MaxEdge, err = v2Int(m, "max_edge", defEdge, 128, 4096); err != nil {
		return spec, err
	}
	if spec.Format, err = v2String(m, "format", v2DefaultFormat, "webp", "jpeg", "png", "auto"); err != nil {
		return spec, err
	}
	if spec.Auto, err = parseDesktopAutoPolicy(m, spec.Format); err != nil {
		return spec, err
	}
	if raw, ok := m["controls"]; ok {
		if spec.Controls, ok = raw.(bool); !ok {
			return spec, errors.New("controls must be a boolean")
		}
		spec.Controls = spec.Controls && spec.Mode != "none" && spec.Mode != "controls"
	}
	return parseObservedPart(m, spec)
}

// parseObservedPart reads which part of the window mode region means.
func parseObservedPart(m map[string]any, spec observeSpec) (observeSpec, error) {
	_, region := m["region"]
	_, control := m["control"]
	_, text := m["text"]
	_, space := m["space"]
	if spec.Mode != "region" {
		if region || control || text || space {
			return spec, errors.New("region, control, text and space are only valid with mode region")
		}
		return spec, nil
	}
	if control && (region || text || space) || text && (region || space) {
		return spec, errors.New("name the part by region, or by control, or by text")
	}
	var err error
	switch {
	case control:
		spec.Control, err = v2Int(m, "control", 0, 1, listedControls)
	case text:
		spec.Text, err = parseNamedText(m["text"], "text")
	default:
		if spec.Region, err = parseRegion(m["region"]); err != nil {
			return spec, err
		}
		var from string
		from, err = v2String(m, "space", "screen", "screen", "image")
		spec.Image = from == "image"
	}
	return spec, err
}

func parseCondition(raw any, wait bool) (string, any, error) {
	m, ok := raw.(map[string]any)
	if !ok || len(m) != 1 {
		return "", nil, errors.New("condition must be an object with exactly one condition")
	}
	for k, v := range m {
		switch k {
		case "title_contains":
			s, ok := v.(string)
			if !ok || s == "" || len(s) > 256 {
				return "", nil, errors.New("title_contains must be a nonempty string of at most 256 bytes")
			}
			return k, s, nil
		case "window_in_scope":
			if v != true {
				return "", nil, errors.New("window_in_scope must be true")
			}
			return k, true, nil
		case "region_change", "region_changed":
			if (k == "region_change") != wait {
				return "", nil, fmt.Errorf("%s is only valid for its wait_for or verify action", k)
			}
			fields, ok := v.(map[string]any)
			if !ok || len(fields) != 1 {
				return "", nil, fmt.Errorf("%s requires a rect", k)
			}
			rect, err := parseRegion(fields["rect"])
			if err != nil {
				return "", nil, err
			}
			return k, rect, nil
		case "image_hash_differs":
			if wait {
				return "", nil, errors.New("image_hash_differs is only valid for verify")
			}
			fields, ok := v.(map[string]any)
			if !ok || len(fields) != 1 {
				return "", nil, errors.New("image_hash_differs requires a prior hash")
			}
			hash, _ := fields["hash"].(string)
			if _, err := hex.DecodeString(hash); len(hash) != 16 || err != nil {
				return "", nil, errors.New("image_hash_differs requires a 16-character hexadecimal observation hash")
			}
			return k, strings.ToLower(hash), nil
		case "text_visible":
			text, err := parseNamedText(v, k)
			return k, text, err
		case "text_in_region":
			if !wait {
				return "", nil, errors.New("text_in_region is only valid for wait_for")
			}
			condition, err := parseSemanticTextCondition(v)
			return k, condition, err
		case "value_equals", "value_matches":
			if wait {
				return "", nil, fmt.Errorf("%s is only valid for verify", k)
			}
			value, err := parseSemanticCondition(k, v)
			if err != nil {
				return "", nil, err
			}
			return k, value, nil
		case "file_exists":
			if wait {
				return "", nil, errors.New("file_exists is only valid for verify")
			}
			fields, ok := v.(map[string]any)
			if !ok {
				return "", nil, errors.New("file_exists requires path and optional min_bytes")
			}
			for key := range fields {
				if key != "path" && key != "min_bytes" {
					return "", nil, errors.New("file_exists accepts only path and min_bytes")
				}
			}
			path, ok := fields["path"].(string)
			if !ok || !filepath.IsAbs(path) || len(path) > 4096 || strings.ContainsRune(path, 0) {
				return "", nil, errors.New("file_exists path must be an absolute local path")
			}
			minBytes, err := v2Int(fields, "min_bytes", 0, 0, 2147483647)
			if err != nil {
				return "", nil, err
			}
			return k, fileCondition{path: path, minBytes: int64(minBytes)}, nil
		case "window_change", "region_stable":
			if !wait {
				return "", nil, fmt.Errorf("%s is only valid for wait_for", k)
			}
			if v != true {
				msg := fmt.Sprintf(`%s must be the boolean true, for example {"%s": true}`, k, k)
				if k == "region_stable" {
					msg += "; it takes no rect and waits until the in-scope window stops changing (use region_change {rect} to wait for one area)"
				}
				return "", nil, errors.New(msg)
			}
			return k, true, nil
		}
		return "", nil, fmt.Errorf("unsupported condition %q", k)
	}
	return "", nil, errors.New("condition is empty")
}

func parsePair(raw any, name string) (image.Point, error) {
	pair, ok := raw.([]any)
	if !ok || len(pair) != 2 {
		return image.Point{}, fmt.Errorf("%s must be [x,y]", name)
	}
	x, err := desktopInteger(map[string]any{"x": pair[0]}, "x")
	if err != nil {
		return image.Point{}, err
	}
	y, err := desktopInteger(map[string]any{"y": pair[1]}, "y")
	return image.Pt(x, y), err
}

func validateV2Action(a map[string]any) error {
	kind, _ := a["type"].(string)
	if kind == "draw" {
		return errors.New("draw is a contract 1 multi-point action. Contract 2 drag supports a straight segment only. No input sent")
	}
	if kind == "wait" {
		return errors.New(`wait is a contract 1 action. In contract 2 use {"type": "wait_for", "condition": {"title_contains": "..."}}. No input sent`)
	}
	fields, ok := v2Fields[kind]
	if !ok {
		return errors.New("type must be one of " + v2TypeList())
	}
	for f := range a {
		if !fields[f] {
			allowed := make([]string, 0, len(fields))
			for name := range fields {
				allowed = append(allowed, name)
			}
			sort.Strings(allowed)
			return fmt.Errorf("unexpected field %q for %s; allowed fields: %s", f, kind, strings.Join(allowed, ", "))
		}
	}
	if _, err := parseSettle(a["settle"], defaultSettle); err != nil {
		return err
	}
	if c, ok := a["verify"]; ok {
		if _, _, err := parseCondition(c, false); err != nil {
			return fmt.Errorf("verify: %w", err)
		}
	}
	if kind != "activate" {
		if raw, present := a["scope_id"]; present {
			scope, ok := raw.(string)
			if !ok || len(scope) != 32 {
				return errors.New("scope_id must be a 32-character observed identity")
			}
		}
	}
	switch kind {
	case "activate":
		app, _ := a["app"].(string)
		id, _ := a["window_id"].(string)
		scope, _ := a["scope_id"].(string)
		count := 0
		for _, selector := range []string{app, id, scope} {
			if selector != "" {
				count++
			}
		}
		if count != 1 {
			return errors.New("activate requires exactly one of app, window_id or scope_id")
		}
		if scope != "" && len(scope) != 32 {
			return errors.New("scope_id must be a 32-character observed identity")
		}
		if app != "" && (len(app) > 128 || strings.ContainsAny(app, "/\\:\x00")) {
			return errors.New("app must be an installed application name")
		}
		if id != "" && len(id) != 32 {
			return errors.New("window_id must be a 32-character observed identity")
		}
	case "open":
		app, _ := a["app"].(string)
		if app == "" || len(app) > 128 || strings.ContainsAny(app, "/\\:\x00") {
			return errors.New("app must be an installed application name")
		}
		if t, ok := a["expect_title"]; ok {
			if s, ok := t.(string); !ok || s == "" || len(s) > 256 {
				return errors.New("expect_title must be a nonempty string")
			}
		}
	case "key":
		keys, _ := a["keys"].(string)
		if _, err := parseKeys(keys); err != nil {
			return err
		}
		if _, err := v2Int(a, "repeat", 1, 1, 100); err != nil {
			return err
		}
		if raw, present := a["platform_shortcuts"]; present {
			if _, ok := raw.(bool); !ok {
				return errors.New("platform_shortcuts must be a boolean")
			}
		}
	case "type":
		text, ok := a["text"].(string)
		if !ok || text == "" || !utf8.ValidString(text) || utf8.RuneCountInString(text) > 4000 || strings.ContainsRune(text, 0) {
			return errors.New("text must be 1-4000 valid Unicode characters")
		}
		if _, err := v2String(a, "newline", "enter", "enter", "literal"); err != nil {
			return err
		}
		if _, err := v2String(a, "tab", "key", "key", "literal"); err != nil {
			return err
		}
		if _, err := v2String(a, "commit", "none", "none", "enter", "tab"); err != nil {
			return err
		}
	case "click", "move", "scroll", "press":
		if kind == "press" && !namedClick(a) {
			return errors.New("press needs text or control, the number from a list of controls")
		}
		if namedClick(a) {
			places := []string{"x", "y", "space"}
			if _, numbered := a["control"]; numbered {
				if _, err := v2Int(a, "control", 0, 1, listedControls); err != nil {
					return err
				}
				places = append(places, "text")
			} else if _, err := parseNamedText(a["text"], "text"); err != nil {
				return err
			}
			for _, place := range places {
				if _, both := a[place]; both {
					return errors.New(kind + " takes either text, or control, or x and y")
				}
			}
			if _, err := v2Int(a, "timeout_ms", 5000, 100, 30_000); err != nil {
				return err
			}
		} else if _, waits := a["timeout_ms"]; waits {
			return errors.New("timeout_ms of a click needs text or control")
		} else if _, err := desktopPoint(a); err != nil {
			return err
		}
		if _, err := v2String(a, "space", "screen", "screen", "image"); err != nil {
			return err
		}
		if kind == "click" {
			if _, err := v2String(a, "button", "left", "left", "right"); err != nil {
				return err
			}
			if _, err := v2Int(a, "count", 1, 1, 3); err != nil {
				return err
			}
			if _, err := parseClickModifiers(a); err != nil {
				return err
			}
		}
		if kind == "scroll" {
			dx, err := v2Int(a, "dx", 0, -120, 120)
			if err != nil {
				return err
			}
			dy, err := v2Int(a, "dy", 0, -120, 120)
			if err != nil {
				return err
			}
			if dx == 0 && dy == 0 {
				return errors.New("scroll requires nonzero dx or dy")
			}
		}
	case "drag":
		if _, err := parsePair(a["from"], "from"); err != nil {
			return err
		}
		if _, err := parsePair(a["to"], "to"); err != nil {
			return err
		}
		if _, err := v2String(a, "space", "screen", "screen", "image"); err != nil {
			return err
		}
		if _, err := v2Int(a, "steps", 12, 2, 64); err != nil {
			return err
		}
		if _, err := v2Int(a, "hold_ms", 50, 0, 500); err != nil {
			return err
		}
	case "session":
		return errors.New("session has to be the only step of its call")
	case "background":
		return validateBackground(a)
	case "move_window":
		return validateMoveWindow(a)
	case "stroke":
		points, ok := a["points"].([]any)
		if !ok || len(points) < 2 || len(points) > 64 {
			return errors.New("points takes 2-64 places like [[100, 200], [300, 220]]")
		}
		for _, p := range points {
			if _, err := parsePair(p, "each of the points"); err != nil {
				return err
			}
		}
		if _, err := v2String(a, "space", "screen", "screen", "image"); err != nil {
			return err
		}
	case "invoke":
		if _, err := semanticRef(a["element_ref"]); err != nil {
			return err
		}
	case "wait_for":
		if _, _, err := parseCondition(a["condition"], true); err != nil {
			return err
		}
		if _, err := v2Int(a, "timeout_ms", 5000, 100, 30_000); err != nil {
			return err
		}
	case "observe":
		if _, err := parseObserve(a); err != nil {
			return err
		}
	case "verify":
		if _, _, err := parseCondition(a["condition"], false); err != nil {
			return err
		}
	}
	return nil
}

func parseClickModifiers(a map[string]any) (computer.Modifier, error) {
	raw, present := a["modifiers"]
	if !present {
		return 0, nil
	}
	items, ok := raw.([]any)
	if !ok || len(items) > 4 {
		return 0, errors.New("modifiers requires an array of up to four modifier names")
	}
	var mods computer.Modifier
	for _, item := range items {
		name, ok := item.(string)
		if !ok || strings.Contains(name, "+") {
			return 0, errors.New("invalid click modifier")
		}
		key, err := computer.ParseKeyChord(name + "+enter")
		if err != nil || key.Mods&mods != 0 {
			return 0, errors.New("invalid or duplicate click modifier")
		}
		mods |= key.Mods
	}
	return mods, nil
}

const v2TypingMS = 4 // for one character

// v2ImpliedBatchTimeout widens the default batch deadline so that the batch's
// own wait_for timeouts fit, plus a margin for input and settle. A caller who
// asked a wait_for for 25 s without a batch timeout_ms otherwise hit the 10 s
// default and got DEADLINE_EXCEEDED with an unknown outcome. Bounded by the
// same 30 s maximum an explicit timeout_ms accepts. Long text adds the time that
// the slowest editor seen needs for it (Notepad of Windows 11).
func v2ImpliedBatchTimeout(actions []any, defaultMS int) int {
	waits, typing := 0, 0
	for _, item := range actions {
		a, ok := item.(map[string]any)
		if ok && a["type"] == "type" {
			text, _ := a["text"].(string)
			typing += utf8.RuneCountInString(text) * v2TypingMS
		}
		if !ok || a["type"] != "wait_for" && !namedClick(a) {
			continue
		}
		ms, err := v2Int(a, "timeout_ms", 5000, 100, 30_000)
		if err != nil {
			continue
		}
		waits += ms
	}
	if implied := waits + 3000; waits > 0 && implied > defaultMS {
		defaultMS = implied
	}
	defaultMS += typing
	if defaultMS > 30_000 {
		defaultMS = 30_000
	}
	return defaultMS
}

func parseDesktopUseV2(v *visionRuntime, args map[string]any) (v2Options, []map[string]any, error) {
	opts := v2Options{timeout: 10 * time.Second, settle: defaultSettle, observe: observeSpec{Mode: "window", MaxEdge: v2DefaultMaxEdge, Format: v2DefaultFormat}}
	for k := range args {
		switch k {
		case "contract", "actions", "timeout_ms", "settle", "observe", "expected_scope", "expected_window", "expected_epoch":
		default:
			return opts, nil, fmt.Errorf("unexpected argument %q", k)
		}
	}
	raw, ok := args["actions"].([]any)
	if !ok || len(raw) == 0 || len(raw) > v2MaxActions {
		return opts, nil, fmt.Errorf("actions must contain 1-%d operations", v2MaxActions)
	}
	ms, err := v2Int(args, "timeout_ms", 10_000, 100, 30_000)
	if err != nil {
		return opts, nil, err
	}
	if _, explicit := args["timeout_ms"]; !explicit {
		ms = v2ImpliedBatchTimeout(raw, ms)
	}
	opts.timeout = time.Duration(ms) * time.Millisecond
	if opts.settle, err = parseSettle(args["settle"], defaultSettle); err != nil {
		return opts, nil, err
	}
	if o, ok := args["observe"]; ok {
		m, ok := o.(map[string]any)
		if !ok {
			return opts, nil, errors.New("observe must be an object")
		}
		for k := range m {
			// The final observation takes what an observe action takes.
			if k == "type" || k == "scope_id" || !v2Fields["observe"][k] {
				return opts, nil, fmt.Errorf("unexpected observe field %q", k)
			}
		}
		if opts.observe, err = parseObserve(m); err != nil {
			return opts, nil, err
		}
	}
	if s, ok := args["expected_scope"]; ok {
		id, ok := s.(string)
		if !ok || len(id) != 32 {
			return opts, nil, errors.New("expected_scope must be a 32-character scope identity")
		}
		opts.expectedScope = id
	}
	if opts.expectedWindow, err = parseDesktopExpectedWindow(args); err != nil {
		return opts, nil, err
	}
	if _, exists := args["expected_epoch"]; exists {
		epoch, err := desktopInteger(args, "expected_epoch")
		if err != nil || epoch < 0 {
			return opts, nil, errors.New("expected_epoch must be an integer from 0 through 2147483647")
		}
		opts.expectedEpoch = &epoch
	}
	if _, ok := v.backend.(computer.ControlFinder); !ok && needsControls(opts.observe) {
		return opts, nil, fmt.Errorf("%w: controls cannot be listed on this desktop; observe with mode window", computer.ErrUnavailable)
	}
	actions := make([]map[string]any, 0, len(raw))
	for i, item := range raw {
		a, ok := item.(map[string]any)
		if !ok {
			return opts, nil, fmt.Errorf("action %d must be an object", i+1)
		}
		if err := validateV2Action(a); err != nil {
			return opts, nil, fmt.Errorf("action %d: %w", i+1, err)
		}
		kind := a["type"].(string)
		if kind == "key" {
			if _, ok := v.inputBackend().(computer.Keyer); !ok {
				return opts, nil, fmt.Errorf("action %d: %w: named keys are unavailable on this desktop", i+1, computer.ErrUnavailable)
			}
		}
		if kind == "activate" {
			if _, ok := v.backend.(computer.AppController); !ok {
				return opts, nil, fmt.Errorf("action %d: %w: activation is unavailable on this desktop", i+1, computer.ErrUnavailable)
			}
		}
		if observed, _ := parseObserve(a); namedClick(a) || kind == "observe" && needsControls(observed) {
			if _, ok := v.backend.(computer.ControlFinder); !ok {
				return opts, nil, fmt.Errorf("action %d: %w: controls cannot be found by their text on this desktop; look at a picture and click x and y", i+1, computer.ErrUnavailable)
			}
		}
		if kind == "drag" || kind == "stroke" {
			if _, ok := v.inputBackend().(computer.Drawer); !ok {
				return opts, nil, fmt.Errorf("action %d: %w: dragging is unavailable on this desktop", i+1, computer.ErrUnavailable)
			}
		}
		actions = append(actions, a)
	}
	return opts, actions, validateBackgroundBatch(actions)
}
