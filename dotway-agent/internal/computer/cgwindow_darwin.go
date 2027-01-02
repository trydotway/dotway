package computer

import (
	"context"
	"errors"
	"image"
	"math"
	"strings"
	"unsafe"
)

const (
	cgWindowListOnScreenOnly           = 1 << 0
	cgWindowListExcludeDesktopElements = 1 << 4
	cgWindowImageBoundsIgnoreFraming   = 1 << 0
	cgWindowImageShouldBeOpaque        = 1 << 1
	cgWindowImageNominalResolution     = 1 << 4
	cfNumberSInt64Type                 = 4
	maxDarwinWindowInfo                = 1024
)

func (q *quartzAPI) cgWindowInfo(ctx context.Context) ([]darwinCGWindow, error) {
	return q.cgWindowInfoOptions(ctx, cgWindowListExcludeDesktopElements)
}

func (q *quartzAPI) cgWindowInfoOptions(ctx context.Context, options uint32) ([]darwinCGWindow, error) {
	return q.cgWindows(ctx, options, true)
}

func (q *quartzAPI) cgWindows(ctx context.Context, options uint32, titles bool) ([]darwinCGWindow, error) {
	if q.windowInfo == nil || q.dictValue == nil || q.rectFromDict == nil {
		return nil, ErrUnavailable
	}
	list := q.windowInfo(options, 0)
	if list == 0 {
		return nil, ErrUnavailable
	}
	defer q.release(list)
	count := q.arrayCount(list)
	if count < 0 || count > maxDarwinWindowInfo {
		return nil, ErrUnavailable
	}
	keys := make(map[string]uintptr, 5)
	for _, name := range []string{"kCGWindowOwnerPID", "kCGWindowNumber", "kCGWindowBounds", "kCGWindowName", "kCGWindowLayer"} {
		key := q.cfString(name)
		if key == 0 {
			for _, ref := range keys {
				q.release(ref)
			}
			return nil, ErrUnavailable
		}
		keys[name] = key
	}
	defer func() {
		for _, ref := range keys {
			q.release(ref)
		}
	}()

	out := make([]darwinCGWindow, 0, min(count, 128))
	for i := 0; i < count; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		dict := q.arrayValue(list, i)
		if dict == 0 {
			continue
		}
		pid64, ok := q.cgDictionaryInt64(dict, keys["kCGWindowOwnerPID"])
		if !ok || pid64 <= 0 || pid64 > math.MaxInt32 {
			continue
		}
		number64, ok := q.cgDictionaryInt64(dict, keys["kCGWindowNumber"])
		if !ok || number64 <= 0 || number64 > math.MaxUint32 {
			continue
		}
		layer64, ok := q.cgDictionaryInt64(dict, keys["kCGWindowLayer"])
		if !ok || layer64 < math.MinInt32 || layer64 > math.MaxInt32 {
			continue
		}
		boundsRef := q.dictValue(dict, keys["kCGWindowBounds"])
		var rect cgRect
		if boundsRef == 0 || !q.rectFromDict(boundsRef, &rect) {
			continue
		}
		bounds := rect.image()
		if bounds.Empty() {
			continue
		}
		var title string
		if titles {
			if titleRef := q.dictValue(dict, keys["kCGWindowName"]); titleRef != 0 && q.cfTypeID(titleRef) == q.stringTypeID() {
				title, _ = q.copyString(titleRef, 4096)
			}
		}
		out = append(out, darwinCGWindow{
			number: uint32(number64),
			pid:    int32(pid64),
			layer:  int32(layer64),
			bounds: bounds,
			title:  strings.ToValidUTF8(title, ""),
		})
	}
	return out, nil
}

func (q *quartzAPI) cgDictionaryInt64(dict, key uintptr) (int64, bool) {
	if dict == 0 || key == 0 {
		return 0, false
	}
	value := q.dictValue(dict, key)
	if value == 0 || q.cfTypeID(value) != q.numberTypeID() {
		return 0, false
	}
	var out int64
	if !q.numberValue(value, cfNumberSInt64Type, unsafe.Pointer(&out)) {
		return 0, false
	}
	return out, true
}

// corroborateAXWindow finds the window server's entry of an accessibility
// window and returns it with the title that belongs to it.
func (q *quartzAPI) corroborateAXWindow(ctx context.Context, window uintptr, pid int32, bounds image.Rectangle) (darwinCGWindow, string, error) {
	for attempt := 0; ; attempt++ {
		title, _ := q.axString(window, "AXTitle", 4096)
		items, err := q.cgWindowInfo(ctx)
		if err != nil {
			return darwinCGWindow{}, "", err
		}
		item, err := matchDarwinWindow(items, pid, bounds, title)
		// While a person or a stroke drags a window, only the window server
		// knows its place: the app hears of it when the button is released.
		if errors.Is(err, errWindowElsewhere) {
			if moved, ok := restingWindows.moved(items, pid, uint64(q.cfHash(window))); ok {
				return moved, title, nil
			}
		}
		// Title and list are two questions. A title that changed in between
		// fits no window of a pair at the same place: ask once more.
		if err != nil && attempt == 0 && errors.Is(err, errWindowAmbiguous) {
			continue
		}
		// Two windows with the same page, or maximized ones with a title that
		// macOS withholds: the one with the keyboard lies in front of the others.
		if errors.Is(err, errWindowAmbiguous) && q.focusedWindowIs(window, pid) {
			front, listErr := q.cgWindowInfoOptions(ctx, cgWindowListOnScreenOnly|cgWindowListExcludeDesktopElements)
			if listErr != nil {
				return darwinCGWindow{}, "", listErr
			}
			if first, ok := firstDarwinWindow(front, pid, bounds); ok && q.focusedWindowIs(window, pid) {
				return first, title, nil
			}
		}
		return item, title, err
	}
}

func (q *quartzAPI) focusedWindowIs(window uintptr, pid int32) bool {
	app := q.makeAXApp(pid)
	if app == 0 {
		return false
	}
	defer q.release(app)
	focused := q.attribute(app, "AXFocusedWindow")
	if focused == 0 {
		return false
	}
	defer q.release(focused)
	return q.cfEqual(window, focused)
}
