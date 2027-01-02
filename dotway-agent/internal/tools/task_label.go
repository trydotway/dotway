package tools

import (
	"context"
	"runtime"
	"strings"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

// The badge says what the AI works on. Most AIs never send a title of their
// own accord, so desktop_use carries one as "task" (engine.ExecutionMeta), and
// without it the badge names the step that was asked for. That label comes only
// from the request: an app name the caller gave, or the kind of step. It never
// holds typed text, words on the screen, window titles or anything observed.

type taskLabelKey struct{}

func withTaskLabel(ctx context.Context, name string, args map[string]any) context.Context {
	vietnamese := engine.ExecutionMetaFromContext(ctx).BadgeVietnamese
	label := taskLabel(name, args, vietnamese == nil || vietnamese.Load())
	if label == "" {
		return ctx
	}
	return context.WithValue(ctx, taskLabelKey{}, label)
}

func taskLabelFrom(ctx context.Context) string {
	label, _ := ctx.Value(taskLabelKey{}).(string)
	return label
}

var stepLabels = map[string][2]string{
	"click": {"Bấm chuột", "Clicking"}, "press": {"Bấm nút", "Pressing a button"}, "invoke": {"Bấm nút", "Pressing a button"},
	"type": {"Nhập nội dung", "Typing"}, "key": {"Dùng phím tắt", "Using the keyboard"},
	"scroll": {"Cuộn trang", "Scrolling"}, "drag": {"Kéo thả", "Dragging"}, "draw": {"Vẽ", "Drawing"}, "move": {"Di chuột", "Moving the pointer"},
}

// taskLabel names the first step that matters. Opening an app says the most,
// text says more than the click that chose its field.
func taskLabel(name string, args map[string]any, vietnamese bool) string {
	say := func(l [2]string) string {
		if vietnamese {
			return l[0]
		}
		return l[1]
	}
	switch name {
	case "desktop.click":
		return say(stepLabels["click"])
	case "desktop.type":
		return say(stepLabels["type"])
	case "desktop.use":
	default:
		return ""
	}
	steps, _ := args["actions"].([]any)
	best, rank := "", 0
	for _, item := range steps {
		step, _ := item.(map[string]any)
		kind, _ := step["type"].(string)
		label, weight := "", 0
		switch kind {
		case "open", "activate":
			app, _ := step["app"].(string)
			if app == "" {
				app, _ = step["target"].(string)
			}
			if app = strings.TrimSuffix(strings.TrimSpace(app), ".exe"); app != "" {
				label, weight = say([2]string{"Mở ", "Opening "})+app, 4
			}
		case "type":
			label, weight = say(stepLabels[kind]), 3
		case "click", "press", "invoke", "drag", "draw":
			label, weight = say(stepLabels[kind]), 2
		case "key", "scroll", "move":
			label, weight = say(stepLabels[kind]), 1
		}
		if weight > rank {
			best, rank = label, weight
		}
	}
	if clean, err := normalizeTaskTitle(best); err == nil {
		return clean
	}
	return ""
}

// followsSystem tells whether a shortcut is one that Windows itself takes,
// like Win+R. It brings another window to the front, which is its purpose. On a
// Mac the shortcuts of the app itself use Command and are not among them.
func followsSystem(chord computer.KeyChord) bool {
	return computer.SystemShortcut(shortcutPlatform, chord)
}

// shortcutPlatform is a variable for the tests of the other systems.
var shortcutPlatform = runtime.GOOS
