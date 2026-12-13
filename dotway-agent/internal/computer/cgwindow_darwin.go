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

type darwinCGWindow struct {
	number uint32
	pid    int32
	layer  int32
	bounds image.Rectangle
	title  string
}

func (q *quartzAPI) cgWindowInfo(ctx context.Context) ([]darwinCGWindow, error) {
	return q.cgWindowInfoOptions(ctx, cgWindowListExcludeDesktopElements)
}

func (q *quartzAPI) cgWindowInfoOptions(ctx context.Context, options uint32) ([]darwinCGWindow, error) {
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
		if titleRef := q.dictValue(dict, keys["kCGWindowName"]); titleRef != 0 && q.cfTypeID(titleRef) == q.stringTypeID() {
			title, _ = q.copyString(titleRef, 4096)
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

func (q *quartzAPI) corroborateAXWindow(ctx context.Context, pid int32, bounds image.Rectangle, title string) (darwinCGWindow, error) {
	items, err := q.cgWindowInfo(ctx)
	if err != nil {
		return darwinCGWindow{}, err
	}
	var matches []darwinCGWindow
	for _, item := range items {
		if item.pid != pid || item.layer != 0 || !darwinBoundsClose(item.bounds, bounds) {
			continue
		}
		matches = append(matches, item)
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 && title != "" {
		var titled []darwinCGWindow
		for _, item := range matches {
			if item.title != "" && item.title == title {
				titled = append(titled, item)
			}
		}
		if len(titled) == 1 {
			return titled[0], nil
		}
	}
	if len(matches) == 0 {
		return darwinCGWindow{}, errors.Join(ErrScopeDenied, errors.New("AX window is not corroborated by CGWindowList"))
	}
	return darwinCGWindow{}, errors.Join(ErrScopeDenied, errors.New("AX window identity is ambiguous in CGWindowList"))
}

func darwinBoundsClose(a, b image.Rectangle) bool {
	const tolerance = 2
	return absDarwin(a.Min.X-b.Min.X) <= tolerance &&
		absDarwin(a.Min.Y-b.Min.Y) <= tolerance &&
		absDarwin(a.Max.X-b.Max.X) <= tolerance &&
		absDarwin(a.Max.Y-b.Max.Y) <= tolerance
}

func absDarwin(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
