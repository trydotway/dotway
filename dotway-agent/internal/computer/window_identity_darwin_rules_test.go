package computer

import (
	"context"
	"errors"
	"image"
	"testing"
)

// macWindows plays the two places that macOS asks about a window: what
// accessibility says of the focused one, and the list of the window server.
type macWindows struct {
	pid        int32
	focusTitle string
	hash       uint64
	bounds     image.Rectangle
	list       []darwinCGWindow
}

func (m macWindows) active() (string, error) {
	item, err := matchDarwinWindow(m.list, m.pid, m.bounds, m.focusTitle)
	if err != nil {
		return "", err
	}
	return darwinAXWindowID(m.pid, item.number, m.hash, ""), nil
}

// typeText repeats the check of the window every 16 characters, as Type does.
func typeText(ctx context.Context, text string, afterRune func(int)) (int, error) {
	typed := 0
	for range text {
		if (typed+1)%16 == 0 {
			if err := checkInput(ctx, nil); err != nil {
				return typed, err
			}
		}
		typed++
		afterRune(typed)
	}
	return typed, nil
}

var errFocusMoved = errors.New("focus moved")

func TestTypingFollowsTheWindowAndNotItsTitle(t *testing.T) {
	const text = "Tiêu đề đổi theo từng chữ được gõ vào trang này" // 47 characters
	frame := image.Rect(100, 80, 900, 700)
	start := macWindows{pid: 5, focusTitle: "0", hash: 0xa1, bounds: frame, list: []darwinCGWindow{
		{number: 42, pid: 5, bounds: frame, title: "0"},
		{number: 43, pid: 5, bounds: frame, title: "another document"}, // same app, same place
		{number: 50, pid: 9, bounds: frame, title: "0"},                // another app
	}}
	for name, tc := range map[string]struct {
		after func(*macWindows, int)
		typed int // 47: all of it
	}{
		"title of a page that counts": {func(m *macWindows, n int) {
			m.focusTitle = text[:n]
			m.list[0].title = text[:n]
		}, 47},
		"title taken away": {func(m *macWindows, n int) { m.focusTitle, m.list[1].bounds = "", image.Rect(0, 0, 9, 9) }, 47},
		"sibling window with the same accessibility hash": {func(m *macWindows, n int) {
			if n == 17 {
				m.focusTitle = "another document"
			}
		}, 31},
		"window closed and a new one at its place": {func(m *macWindows, n int) {
			if n == 17 {
				m.list[0].number = 60
			}
		}, 31},
		"sibling window at another place": {func(m *macWindows, n int) {
			if n == 17 {
				m.hash, m.bounds = 0xa2, image.Rect(0, 0, 300, 300)
				m.list = append(m.list, darwinCGWindow{number: 44, pid: 5, bounds: m.bounds, title: "0"})
			}
		}, 31},
		"window gone": {func(m *macWindows, n int) {
			if n == 17 {
				m.list = m.list[1:2]
			}
		}, 31},
	} {
		t.Run(name, func(t *testing.T) {
			now := start
			now.list = append([]darwinCGWindow(nil), start.list...)
			expected, err := now.active()
			if err != nil || expected == "" {
				t.Fatalf("no identity at the start: %q %v", expected, err)
			}
			ctx := WithInputCheck(t.Context(), func(context.Context, *image.Point) error {
				if id, err := now.active(); err != nil || id != expected {
					return errors.Join(errFocusMoved, err)
				}
				return nil
			})
			typed, err := typeText(ctx, text, func(n int) { tc.after(&now, n) })
			if typed != tc.typed || (err == nil) != (tc.typed == 47) {
				t.Fatalf("typed %d of 47, want %d: %v", typed, tc.typed, err)
			}
		})
	}
}

func TestDarwinWindowIdentity(t *testing.T) {
	id := darwinAXWindowID(5, 42, 0xa1, "main")
	if len(id) != 32 || id != darwinAXWindowID(5, 42, 0xa1, "main") {
		t.Fatalf("identity is not stable: %q", id)
	}
	for name, other := range map[string]string{
		"process":    darwinAXWindowID(6, 42, 0xa1, "main"),
		"window":     darwinAXWindowID(5, 43, 0xa1, "main"),
		"element":    darwinAXWindowID(5, 42, 0xa2, "main"),
		"identifier": darwinAXWindowID(5, 42, 0xa1, "panel"),
	} {
		if other == "" || other == id {
			t.Errorf("another %s has the same identity", name)
		}
	}
	for name, none := range map[string]string{
		"process": darwinAXWindowID(0, 42, 0xa1, ""), "window": darwinAXWindowID(5, 0, 0xa1, ""), "element": darwinAXWindowID(5, 42, 0, ""),
	} {
		if none != "" {
			t.Errorf("identity without a %s", name)
		}
	}
}

func TestMatchDarwinWindow(t *testing.T) {
	a, b := image.Rect(0, 0, 800, 600), image.Rect(50, 50, 400, 300)
	list := []darwinCGWindow{
		{number: 1, pid: 5, layer: 101, bounds: a, title: "one"}, // a menu
		{number: 2, pid: 5, bounds: a, title: "one"},
		{number: 3, pid: 5, bounds: a.Add(image.Pt(2, 0)), title: "two"},
		{number: 4, pid: 5, bounds: b},
		{number: 5, pid: 9, bounds: a, title: "one"},
	}
	for name, tc := range map[string]struct {
		bounds image.Rectangle
		title  string
		number uint32
		want   error
	}{
		"alone, title unknown":        {b, "renamed meanwhile", 4, nil},
		"pair told apart by title":    {a, "two", 3, nil},
		"a browser adds its name":     {a, "two - Google Chrome", 3, nil},
		"pair while the title moves":  {a, "renamed meanwhile", 0, errWindowAmbiguous},
		"pair without a title":        {a, "", 0, errWindowAmbiguous},
		"no window lies at the place": {image.Rect(5, 5, 10, 10), "one", 0, ErrScopeDenied},
	} {
		got, err := matchDarwinWindow(list, 5, tc.bounds, tc.title)
		if got.number != tc.number || !errors.Is(err, tc.want) || tc.want != nil && !errors.Is(err, ErrScopeDenied) {
			t.Errorf("%s: %d %v", name, got.number, err)
		}
	}
}
