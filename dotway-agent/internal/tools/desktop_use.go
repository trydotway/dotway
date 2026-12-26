package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"os/exec"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"dotway.dev/agent/internal/computer"
)

// desktopUse executes a bounded ordered microbatch under the existing vision
// guard. A receipt describes native dispatch, not semantic application success.
func (v *visionRuntime) desktopUse(ctx context.Context, args map[string]any) (any, error) {
	if _, exists := args["contract"]; exists {
		contract, err := desktopInteger(args, "contract")
		if err != nil || (contract != 1 && contract != 2) {
			return nil, errors.New("contract must be 1 or 2")
		}
		if contract == 2 {
			return v.desktopUseV2(ctx, args)
		}
	}
	raw, ok := args["actions"].([]any)
	if !ok || len(raw) == 0 || len(raw) > 8 {
		return nil, errors.New("actions must contain 1-8 operations")
	}
	timeout := 10_000
	if _, exists := args["timeout_ms"]; exists {
		var err error
		timeout, err = desktopInteger(args, "timeout_ms")
		if err != nil || timeout < 100 || timeout > 30_000 {
			return nil, errors.New("timeout_ms must be 100-30000")
		}
	}
	expected, err := parseDesktopExpectedWindow(args)
	if err != nil {
		return nil, err
	}
	var expectedEpoch *int
	if _, exists := args["expected_epoch"]; exists {
		epoch, err := desktopInteger(args, "expected_epoch")
		if err != nil || epoch < 0 {
			return nil, errors.New("expected_epoch must be an integer from 0 through 2147483647")
		}
		expectedEpoch = &epoch
	}
	actions := make([]map[string]any, 0, len(raw))
	for i, item := range raw {
		action, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("action %d must be an object", i+1)
		}
		if err := validateDesktopAction(action); err != nil {
			return nil, fmt.Errorf("action %d: %w", i+1, err)
		}
		if action["type"] == "draw" {
			if _, ok := v.inputBackend().(computer.Drawer); !ok {
				return nil, fmt.Errorf("%w: drawing is unavailable on this desktop", computer.ErrUnavailable)
			}
		}
		actions = append(actions, action)
	}

	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Millisecond)
	defer cancel()
	if err := v.backend.CheckCaptureSession(ctx); err != nil {
		return nil, err
	}
	completed := 0
	receipts := make([]map[string]any, 0, len(actions))
	actionStarted := time.Now()
	stop := func(index int, code string, cause error, uncertain bool) (any, error) {
		status := "failed"
		switch code {
		case "FOCUS_CHANGED":
			status = "focus_changed"
		case "STALE_STATE":
			status = "stale_state"
		case "DEADLINE_EXCEEDED":
			status = "timeout"
		case "CANCELED":
			status = "canceled"
		}
		if uncertain {
			status = "outcome_unknown"
		}
		if index >= 0 {
			if len(receipts) == index {
				receipts = append(receipts, map[string]any{"index": index + 1, "type": actions[index]["type"]})
			}
			receipts[index]["status"] = status
			receipts[index]["code"] = code
			receipts[index]["duration_ms"] = float64(time.Since(actionStarted).Microseconds()) / 1000
			receipts[index]["state_epoch"] = v.epoch
		}
		for i := len(receipts); i < len(actions); i++ {
			receipts = append(receipts, map[string]any{"index": i + 1, "type": actions[i]["type"], "status": "skipped"})
		}
		state := map[string]any{
			"status": status, "code": code, "completed": completed, "receipts": receipts,
			"state_epoch": v.epoch, "retryable": false,
		}
		if index >= 0 {
			state["failed_action"] = index + 1
		}
		return map[string]any{
			"isError": true, "structuredContent": state,
			"content": []any{map[string]any{"type": "text", "text": code + ": " + cause.Error()}},
		}, nil
	}
	if expectedEpoch != nil && uint64(*expectedEpoch) != v.epoch {
		return stop(0, "STALE_STATE", errors.New("local desktop state changed since the supplied epoch"), false)
	}
	if expected != nil {
		current, err := v.checkedDesktopWindow(ctx, expected)
		if err != nil {
			return stop(0, desktopUseErrorCode(err, "FOCUS_CHANGED"), err, false)
		}
		// Upgrade legacy title/bounds-only expectations to the observed identity
		// before any input; never use the ID to find or activate another window.
		expected = &current
	}

	var finalFrame *desktopFrame
	var window computer.Window
	for i, action := range actions {
		actionStarted = time.Now()
		if err := ctx.Err(); err != nil {
			return stop(i, desktopUseErrorCode(err, "NATIVE_ACTION_FAILED"), err, false)
		}
		kind := action["type"].(string)
		receipt := map[string]any{"index": i + 1, "type": kind, "state_epoch": v.epoch}
		receipts = append(receipts, receipt)
		if kind == "click" || kind == "type" || kind == "draw" || kind == "observe" {
			current, err := v.checkedDesktopWindow(ctx, expected)
			if err != nil {
				return stop(i, desktopUseErrorCode(err, "FOCUS_CHANGED"), err, false)
			}
			if expected == nil {
				expected = &current
			}
		}
		switch kind {
		case "open", "wait":
			title, _ := action["expect_title"].(string)
			if kind == "open" {
				if v.scoped(ctx) {
					return stop(i, "SCOPE_DENIED", errors.New("use contract 2 to open an approved application"), false)
				}
				target := action["target"].(string)
				if title == "" {
					title = strings.TrimSuffix(target, ".exe")
				}
				v.invalidateFrame()
				if err := openDesktopApp(target); err != nil {
					return stop(i, desktopUseErrorCode(err, "NATIVE_ACTION_FAILED"), err, true)
				}
				finalFrame = nil
			}
			var current computer.Window
			var err error
			if v.scoped(ctx) {
				err = pollWindow(ctx, v.backend, func(w computer.Window) bool {
					return v.checkScope(ctx, w) == nil && strings.Contains(strings.ToLower(w.Title), strings.ToLower(title))
				}, func(w computer.Window) { current = w })
			} else {
				current, err = waitDesktopWindow(ctx, v.backend, title)
			}
			if err != nil {
				return stop(i, desktopUseErrorCode(err, "NATIVE_ACTION_FAILED"), err, kind == "open")
			}
			expected = &current
			finalFrame = nil
		case "click":
			p, _ := desktopPoint(action)
			if !desktopPointWithinWindow(p, expected) {
				return stop(i, "TARGET_OUTSIDE_WINDOW", errors.New("click is outside the observed window"), false)
			}
			button, _ := action["button"].(string)
			if button == "" {
				button = "left"
			}
			double, _ := action["double"].(bool)
			if err := v.checkScopedPointer(ctx, *expected, p); err != nil {
				return stop(i, desktopScopeCode(err, "FOCUS_CHANGED"), err, false)
			}
			v.invalidateInputFrame()
			if err := v.inputBackend().Click(v.inputContext(ctx, *expected), p, button, double); err != nil {
				return stop(i, desktopUseErrorCode(err, "NATIVE_ACTION_FAILED"), err, true)
			}
			finalFrame = nil
		case "type":
			v.invalidateInputFrame()
			if err := v.inputBackend().Type(v.inputContext(ctx, *expected), action["text"].(string), 0); err != nil {
				return stop(i, desktopUseErrorCode(err, "NATIVE_ACTION_FAILED"), err, true)
			}
			if windowsConsole(expected.ProcessName) {
				receipt["text_delivery"] = "unverified"
			}
			finalFrame = nil
		case "draw":
			points := make([]image.Point, 0, len(action["points"].([]any)))
			for _, rawPoint := range action["points"].([]any) {
				coords := rawPoint.([]any)
				x, _ := desktopInteger(map[string]any{"x": coords[0]}, "x")
				y, _ := desktopInteger(map[string]any{"y": coords[1]}, "y")
				p := image.Pt(x, y)
				if !desktopPointWithinWindow(p, expected) {
					return stop(i, "TARGET_OUTSIDE_WINDOW", errors.New("draw point is outside the observed window"), false)
				}
				if err := v.checkScopedPointer(ctx, *expected, p); err != nil {
					return stop(i, desktopScopeCode(err, "FOCUS_CHANGED"), err, false)
				}
				points = append(points, p)
			}
			v.invalidateInputFrame()
			if err := v.inputBackend().(computer.Drawer).Draw(v.inputContext(ctx, *expected), points); err != nil {
				return stop(i, desktopUseErrorCode(err, "NATIVE_ACTION_FAILED"), err, true)
			}
			finalFrame = nil
		case "observe":
			finalFrame, window, err = v.observeDesktopWindow(ctx, expected)
			if err != nil {
				return stop(i, desktopUseErrorCode(err, "OBSERVATION_FAILED"), err, false)
			}
			receipt["hash"] = finalFrame.hash
			receipt["captured_at"] = finalFrame.capturedAt.UTC().Format(time.RFC3339Nano)
		}
		completed++
		receipt["status"] = "completed"
		if kind == "open" || kind == "click" || kind == "type" || kind == "draw" {
			receipt["status"] = "dispatched"
		}
		receipt["state_epoch"] = v.epoch
		receipt["duration_ms"] = float64(time.Since(actionStarted).Microseconds()) / 1000
	}
	if finalFrame == nil {
		finalFrame, window, err = v.observeDesktopWindow(ctx, expected)
	} else {
		_, err = v.checkedDesktopWindow(ctx, &window)
	}
	if err != nil {
		return stop(-1, desktopUseErrorCode(err, "OBSERVATION_FAILED"), err, false)
	}
	result := desktopImageResult(finalFrame, "desktop-use")
	state := result["structuredContent"].(map[string]any)
	state["status"] = "ready"
	state["completed"] = completed
	state["receipts"] = receipts
	state["window"] = window
	state["retryable"] = false
	state["image_width"], state["image_height"] = finalFrame.width, finalFrame.height
	metadata, _ := json.Marshal(state)
	result["content"].([]any)[1].(map[string]any)["text"] = string(metadata)
	return result, nil
}

var errDesktopFocusChanged = errors.New("focused window changed; observe again before sending input")

func desktopUseErrorCode(err error, fallback string) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "CANCELED"
	case errors.Is(err, context.DeadlineExceeded):
		return "DEADLINE_EXCEEDED"
	case errors.Is(err, errDesktopFocusChanged):
		return "FOCUS_CHANGED"
	default:
		return desktopScopeCode(err, fallback)
	}
}

func parseDesktopExpectedWindow(args map[string]any) (*computer.Window, error) {
	raw, exists := args["expected_window"]
	if !exists {
		return nil, nil
	}
	object, ok := raw.(map[string]any)
	if !ok || (len(object) != 5 && len(object) != 6) {
		return nil, errors.New("expected_window must contain title, x, y, width and height, with optional window_id")
	}
	for key := range object {
		switch key {
		case "title", "x", "y", "width", "height", "window_id":
		default:
			return nil, fmt.Errorf("unexpected expected_window field %q", key)
		}
	}
	title, ok := object["title"].(string)
	if !ok || len(title) > 1024 || !utf8.ValidString(title) || strings.ContainsRune(title, 0) {
		return nil, errors.New("expected_window.title must be valid text of at most 1024 bytes")
	}
	values := make([]int, 4)
	for i, key := range []string{"x", "y", "width", "height"} {
		value, err := desktopInteger(object, key)
		if err != nil {
			return nil, fmt.Errorf("expected_window.%s: %w", key, err)
		}
		values[i] = value
	}
	window := &computer.Window{Title: title, Bounds: computer.Bounds{X: values[0], Y: values[1], Width: values[2], Height: values[3]}}
	if raw, present := object["window_id"]; present {
		id, ok := raw.(string)
		if !ok || len(id) != 32 {
			return nil, errors.New("expected_window.window_id must be a 32-character observed identity")
		}
		for _, ch := range id {
			if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
				return nil, errors.New("expected_window.window_id must be lowercase hexadecimal")
			}
		}
		window.WindowID = id
	}
	if err := validateDesktopWindow(*window); err != nil {
		return nil, err
	}
	return window, nil
}

func validateDesktopWindow(window computer.Window) error {
	if window.Width <= 0 || window.Height <= 0 ||
		int64(window.Width)*int64(window.Height) > computer.MaxCapturePixels ||
		int64(window.X)+int64(window.Width) > 2147483647 ||
		int64(window.Y)+int64(window.Height) > 2147483647 {
		return errors.New("active window exceeds the capture limit")
	}
	return nil
}

func desktopPointWithinWindow(p image.Point, window *computer.Window) bool {
	if window == nil {
		return false
	}
	return p.In(image.Rect(window.X, window.Y, window.X+window.Width, window.Y+window.Height))
}

func (v *visionRuntime) checkedDesktopWindow(ctx context.Context, expected *computer.Window) (computer.Window, error) {
	window, err := v.scopedForeground(ctx)
	if err != nil {
		return computer.Window{}, err
	}
	if err := ctx.Err(); err != nil {
		return computer.Window{}, err
	}
	if err := validateDesktopWindow(window); err != nil {
		return computer.Window{}, err
	}
	if expected != nil && (window.Title != expected.Title || window.Bounds != expected.Bounds ||
		(expected.WindowID != "" && window.WindowID != expected.WindowID)) {
		return computer.Window{}, errDesktopFocusChanged
	}
	return window, nil
}

func (v *visionRuntime) desktopCaptureRect(ctx context.Context, window computer.Window) image.Rectangle {
	rect := image.Rect(window.X, window.Y, window.X+window.Width, window.Y+window.Height)
	displays, err := v.backend.Displays(ctx)
	if err != nil || len(displays) == 0 {
		return rect
	}
	var desktop image.Rectangle
	for _, display := range displays {
		bounds := image.Rect(display.X, display.Y, display.X+display.Width, display.Y+display.Height)
		if bounds.Empty() {
			continue
		}
		if desktop.Empty() {
			desktop = bounds
		} else {
			desktop = desktop.Union(bounds)
		}
	}
	if desktop.Empty() {
		return rect
	}
	if clipped := rect.Intersect(desktop); !clipped.Empty() {
		return clipped
	}
	return rect
}

func (v *visionRuntime) observeDesktopWindow(ctx context.Context, expected *computer.Window) (*desktopFrame, computer.Window, error) {
	window, err := v.checkedDesktopWindow(ctx, expected)
	if err != nil {
		return nil, computer.Window{}, err
	}
	rect := v.desktopCaptureRect(ctx, window)
	frame, err := v.capture(ctx, &rect)
	if err != nil {
		return nil, computer.Window{}, err
	}
	if _, err := v.checkedDesktopWindow(ctx, &window); err != nil {
		return nil, computer.Window{}, err
	}
	return frame, window, nil
}

func validateDesktopAction(action map[string]any) error {
	kind, _ := action["type"].(string)
	permitted := map[string]map[string]bool{
		"open":    {"type": true, "target": true, "expect_title": true},
		"wait":    {"type": true, "expect_title": true},
		"click":   {"type": true, "x": true, "y": true, "button": true, "double": true},
		"type":    {"type": true, "text": true},
		"draw":    {"type": true, "points": true},
		"observe": {"type": true},
	}
	fields, ok := permitted[kind]
	if !ok {
		return errors.New("type must be open, wait, click, type, draw or observe")
	}
	for field := range action {
		if !fields[field] {
			return fmt.Errorf("unexpected field %q", field)
		}
	}
	switch kind {
	case "open":
		target, _ := action["target"].(string)
		if target == "" || len(target) > 260 || strings.ContainsRune(target, 0) ||
			strings.ContainsAny(target, "/\\") {
			return errors.New("target must be one installed application name")
		}
		fallthrough
	case "wait":
		if kind == "wait" && action["expect_title"] == nil {
			return errors.New("expect_title is required")
		}
		if value, exists := action["expect_title"]; exists {
			title, ok := value.(string)
			if !ok || len(title) > 256 || (kind == "wait" && title == "") {
				return errors.New("expect_title must be a nonempty window title for wait")
			}
		}
	case "click":
		if _, err := desktopPoint(action); err != nil {
			return err
		}
		if button, exists := action["button"]; exists && button != "left" && button != "right" {
			return errors.New("button must be left or right")
		}
		if _, exists := action["double"]; exists {
			if _, ok := action["double"].(bool); !ok {
				return errors.New("double must be boolean")
			}
		}
	case "type":
		text, ok := action["text"].(string)
		if !ok || text == "" || !utf8.ValidString(text) || utf8.RuneCountInString(text) > 4000 || strings.ContainsRune(text, 0) {
			return errors.New("text must be 1-4000 valid Unicode characters")
		}
	case "draw":
		points, ok := action["points"].([]any)
		if !ok || len(points) < 2 || len(points) > 64 {
			return errors.New("draw requires 2-64 points")
		}
		for _, point := range points {
			coords, ok := point.([]any)
			if !ok || len(coords) != 2 {
				return errors.New("each point must be [x,y]")
			}
			if _, err := desktopInteger(map[string]any{"x": coords[0]}, "x"); err != nil {
				return err
			}
			if _, err := desktopInteger(map[string]any{"y": coords[1]}, "y"); err != nil {
				return err
			}
		}
	}
	return nil
}

func openDesktopApp(name string) error {
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		cmd = exec.Command("open", "-a", name)
	} else {
		if runtime.GOOS == "windows" {
			switch strings.ToLower(name) {
			case "calculator":
				name = "calc.exe"
			case "paint":
				name = "mspaint.exe"
			case "notepad":
				name = "notepad.exe"
			}
		}
		path, err := exec.LookPath(name)
		if err != nil {
			return err
		}
		cmd = exec.Command(path)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// waitLaunchedWindow waits for the launched application's window. When the
// resolver bound an identity, a window that reports a different scope is not
// adopted even if its title matches.
func waitLaunchedWindow(ctx context.Context, backend computer.Backend, title, identity string) (computer.Window, error) {
	if identity == "" {
		return waitDesktopWindow(ctx, backend, title)
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		window, err := backend.ActiveWindow(ctx)
		if err == nil && window.Width > 0 && window.Height > 0 &&
			(window.ScopeID == "" || window.ScopeID == identity) &&
			strings.Contains(strings.ToLower(window.Title), strings.ToLower(title)) {
			return window, nil
		}
		select {
		case <-ctx.Done():
			return computer.Window{}, ctx.Err()
		case <-ticker.C:
		}
	}
}

func waitDesktopWindow(ctx context.Context, backend computer.Backend, title string) (computer.Window, error) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		window, err := backend.ActiveWindow(ctx)
		if err == nil && window.Width > 0 && window.Height > 0 &&
			strings.Contains(strings.ToLower(window.Title), strings.ToLower(title)) {
			return window, nil
		}
		select {
		case <-ctx.Done():
			return computer.Window{}, ctx.Err()
		case <-ticker.C:
		}
	}
}
