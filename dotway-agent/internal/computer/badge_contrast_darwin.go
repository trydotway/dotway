package computer

import "github.com/ebitengine/purego/objc"

// wantsSolidPanel reads Reduce transparency and Increase contrast, which the
// person sets in System Settings > Accessibility > Display.
func wantsSolidPanel() bool {
	settings := panelSend(panelClass("NSWorkspace"), "sharedWorkspace")
	return objc.Send[bool](settings, objc.RegisterName("accessibilityDisplayShouldReduceTransparency")) ||
		objc.Send[bool](settings, objc.RegisterName("accessibilityDisplayShouldIncreaseContrast"))
}
