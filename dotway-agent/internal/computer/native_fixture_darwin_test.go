package computer

import (
	"context"
	"errors"
	"image"
	"os"
	"strings"

	"github.com/ebitengine/purego/objc"
)

func verifyNativeIdentity() error {
	return verifyFixtureMacIdentity(os.Getuid(), os.Geteuid(), func() error {
		_, err := beginQuartz(context.Background())
		return err
	})
}

func nativeConsent(ctx context.Context, allowed bool) error {
	q, err := beginQuartz(ctx)
	if err != nil {
		return err
	}
	if q.captureWindow == nil {
		return errors.New("Quartz capture API is unavailable; cannot qualify consent")
	}
	return verifyFixtureMacConsent(allowed, q.screenAccess(), q.axTrusted(), q.postAccess())
}

func sendNative[T any](id objc.ID, name string, args ...any) T {
	return objc.Send[T](id, objc.RegisterName(name), args...)
}

func cocoaClass(name string) objc.ID { return objc.ID(objc.GetClass(name)) }

func nativeClipboardEmpty(ctx context.Context) (bool, error) {
	if _, err := beginQuartz(ctx); err != nil {
		return false, err
	}
	board, end, err := pasteboard()
	if err != nil {
		return false, err
	}
	defer end()
	types := sendNative[objc.ID](board, "types")
	return sendNative[uintptr](types, "count") == 0, nil
}

func nativeClearClipboard(ctx context.Context, value string) error {
	got, err := (quartzDesktop{}).ReadClipboard(ctx)
	if err != nil || got != value {
		return errors.New("clipboard changed outside the synthetic fixture")
	}
	board, end, err := pasteboard()
	if err != nil {
		return err
	}
	defer end()
	sendNative[int](board, "clearContents")
	return nil
}

func runNativeWindow(title string, stop <-chan struct{}, emit func(any) error) error {
	q, err := beginQuartz(context.Background())
	if err != nil {
		return err
	}
	pool := sendNative[objc.ID](cocoaClass("NSAutoreleasePool"), "new")
	defer sendNative[uintptr](pool, "drain")
	app := sendNative[objc.ID](cocoaClass("NSApplication"), "sharedApplication")
	if app == 0 {
		return errors.New("cannot initialize fixture AppKit activation")
	}
	if err := ensureFixtureMacRegularActivation(
		func() int { return sendNative[int](app, "activationPolicy") },
		func() bool { return sendNative[bool](app, "setActivationPolicy:", int(0)) },
	); err != nil {
		return err
	}
	sendNative[uintptr](app, "finishLaunching")

	const windowWidth, windowHeight = 360.0, 220.0
	screens := sendNative[objc.ID](cocoaClass("NSScreen"), "screens")
	if sendNative[uintptr](screens, "count") != 1 {
		return errors.New("native fixture requires a single AppKit display")
	}
	screen := sendNative[objc.ID](screens, "objectAtIndex:", uintptr(0))
	screenFrame := sendNative[cgRect](screen, "frame")
	top := screenFrame.Origin.Y + screenFrame.Size.Height
	contentRect := cgRect{
		Origin: cgPoint{X: screenFrame.Origin.X + 80, Y: top - windowHeight - 120},
		Size:   cgSize{Width: windowWidth, Height: windowHeight},
	}
	window := sendNative[objc.ID](cocoaClass("NSWindow"), "alloc")
	window = sendNative[objc.ID](window, "initWithContentRect:styleMask:backing:defer:", contentRect, uintptr(3), uintptr(2), false)
	if window == 0 {
		return errors.New("cannot create native fixture window")
	}
	sendNative[uintptr](window, "setReleasedWhenClosed:", false)
	defer sendNative[uintptr](window, "release")
	defer sendNative[uintptr](window, "close")
	titleValue := q.cfString(title)
	if titleValue == 0 {
		return errors.New("cannot prepare fixture window title")
	}
	defer q.release(titleValue)
	sendNative[uintptr](window, "setTitle:", objc.ID(titleValue))
	green := sendNative[objc.ID](cocoaClass("NSColor"), "colorWithSRGBRed:green:blue:alpha:", 0.13, 0.78, 0.13, 1.0)
	sendNative[uintptr](window, "setBackgroundColor:", green)

	content := sendNative[objc.ID](window, "contentView")
	fieldRect := cgRect{Origin: cgPoint{X: 75, Y: 75}, Size: cgSize{Width: 210, Height: 40}}
	field := sendNative[objc.ID](cocoaClass("NSTextField"), "alloc")
	field = sendNative[objc.ID](field, "initWithFrame:", fieldRect)
	if content == 0 || field == 0 {
		return errors.New("cannot create fixture input field")
	}
	defer sendNative[uintptr](field, "release")
	sendNative[uintptr](content, "addSubview:", field)
	sendNative[uintptr](window, "makeKeyAndOrderFront:", objc.ID(0))
	sendNative[uintptr](app, "activateIgnoringOtherApps:", true)
	if !sendNative[bool](window, "makeFirstResponder:", field) {
		return errors.New("fixture input field could not acquire focus")
	}

	frame := sendNative[cgRect](window, "frame")
	screenContent := sendNative[cgRect](window, "contentRectForFrameRect:", frame)
	toQuartz := func(rect cgRect) image.Rectangle {
		rect.Origin.Y = top - rect.Origin.Y - rect.Size.Height
		return rect.image()
	}
	colorRect := cgRect{Origin: cgPoint{X: screenContent.Origin.X + 16, Y: screenContent.Origin.Y + 16},
		Size: cgSize{Width: 16, Height: 16}}
	inputX := screenContent.Origin.X + fieldRect.Origin.X + fieldRect.Size.Width/2
	inputY := screenContent.Origin.Y + fieldRect.Origin.Y + fieldRect.Size.Height/2
	if err := emit(nativeEvent{Kind: "ready", Window: BoundsOf(toQuartz(frame)), Region: BoundsOf(toQuartz(colorRect)),
		Point: image.Pt(int(inputX), int(top-inputY))}); err != nil {
		return err
	}

	mode := q.cfString("kCFRunLoopDefaultMode")
	if mode == 0 {
		return errors.New("cannot create AppKit event mode")
	}
	defer q.release(mode)
	lastText := ""
	for {
		select {
		case <-stop:
			return nil
		default:
		}
		nextPool := sendNative[objc.ID](cocoaClass("NSAutoreleasePool"), "new")
		err := dispatchFixtureEvent(q, app, window, field, objc.ID(mode), &lastText, emit)
		sendNative[uintptr](nextPool, "drain")
		if err != nil {
			return err
		}
	}
}

func dispatchFixtureEvent(q *quartzAPI, app, window, field, mode objc.ID, lastText *string, emit func(any) error) error {
	deadline := sendNative[objc.ID](cocoaClass("NSDate"), "dateWithTimeIntervalSinceNow:", 0.025)
	event := sendNative[objc.ID](app, "nextEventMatchingMask:untilDate:inMode:dequeue:", ^uintptr(0), deadline, mode, true)
	if event == 0 {
		return nil
	}
	click := sendNative[uintptr](event, "type") == 1 && sendNative[objc.ID](event, "window") == window
	sendNative[uintptr](app, "sendEvent:", event)
	if click {
		if err := emit(nativeEvent{Kind: "click"}); err != nil {
			return err
		}
	}
	editor := sendNative[objc.ID](field, "currentEditor")
	textObject := sendNative[objc.ID](editor, "string")
	if editor == 0 {
		textObject = sendNative[objc.ID](field, "stringValue")
	}
	text, err := q.copyString(uintptr(textObject), 1024)
	if err != nil {
		return errors.New("fixture input could not be read")
	}
	if text == *lastText {
		return nil
	}
	*lastText = text
	switch {
	case text == fixtureScript:
		return emit(nativeEvent{Kind: "typed"})
	case text == fixtureScript+"!":
		return emit(nativeEvent{Kind: "cancel_started"})
	case !strings.HasPrefix(fixtureScript, text):
		return emit(nativeEvent{Kind: "extra_input"})
	default:
		return nil
	}
}
