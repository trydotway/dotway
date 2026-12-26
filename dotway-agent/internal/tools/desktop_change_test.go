package tools

import (
	"image"
	"image/color"
	"testing"
)

func claudeTokens(size image.Point) int { return ((size.X + 27) / 28) * ((size.Y + 27) / 28) }

func changeFixture(t *testing.T, size image.Point) (*referenceFrames, referenceKey, *image.RGBA) {
	t.Helper()
	source := diffPage(size, diffThemes[0])
	frame := shrink(source)
	key, _ := referenceFixture("a")
	key.width, key.height = frame.Rect.Dx(), frame.Rect.Dy()
	refs := &referenceFrames{}
	t.Cleanup(refs.clear)
	if !refs.put(refs.ticket(), key, "before", frame) {
		t.Fatal("reference was not stored")
	}
	return refs, key, source
}

func TestSpec012ChangePlan(t *testing.T) {
	for _, size := range []image.Point{{X: 1920, Y: 1080}, {X: 3840, Y: 2160}, {X: 3440, Y: 1440}, {X: 1000, Y: 700}} {
		refs, key, source := changeFixture(t, size)
		full := claudeTokens(image.Pt(key.width, key.height))

		same := refs.planChange(key, "before", "after", source, shrink(source), nil)
		if same.Change != frameSame || same.Image != nil || same.Hash != "before" {
			t.Errorf("%v: unchanged screen: %+v", size, same.Change)
		}

		red := color.RGBA{200, 0, 0, 255}
		box := image.Rect(size.X/2, size.Y/2, size.X/2+14, size.Y/2+14)
		fillRect(source, box, red)
		frame := shrink(source)
		minor := refs.planChange(key, "before", "after", source, frame, nil)
		if minor.Change != frameMinor || minor.Hash != "after" || !box.In(minor.Changed) || !minor.Changed.In(minor.Area) || !minor.Area.In(source.Rect) {
			t.Fatalf("%v: small change: %s changed %v area %v", size, minor.Change, minor.Changed, minor.Area)
		}
		if minor.Image.Rect.Size() != minor.Area.Size() {
			t.Errorf("%v: a small crop was resized: %v from %v", size, minor.Image.Rect, minor.Area)
		}
		if got := minor.Image.RGBAAt(box.Min.X-minor.Area.Min.X+5, box.Min.Y-minor.Area.Min.Y+5); got != red {
			t.Errorf("%v: the crop shows %v at the change", size, got)
		}
		if tokens := claudeTokens(minor.Image.Rect.Size()); tokens*5 > full {
			t.Errorf("%v: the crop costs %d of %d tokens", size, tokens, full)
		} else {
			t.Logf("%v: one checkbox costs %d of %d tokens", size, tokens, full)
		}

		fillRect(source, image.Rect(0, 0, size.X, size.Y/2), red)
		frame = shrink(source)
		major := refs.planChange(key, "before", "after", source, frame, nil)
		if major.Change != frameMajor || major.Image != frame || major.Area != source.Rect || !major.Changed.Empty() {
			t.Errorf("%v: large change: %s", size, major.Change)
		}
		unknown := refs.planChange(key, "never seen", "after", source, frame, nil)
		if unknown.Change != frameUnknown || unknown.Image != frame || unknown.Hash != "after" {
			t.Errorf("%v: unknown reference: %s", size, unknown.Change)
		}
	}
}

// The largest change that still counts as minor must stay clearly cheaper than
// a normal image, on a 4K screen too.
func TestSpec012LargestCropStaysCheap(t *testing.T) {
	for _, size := range []image.Point{{X: 1920, Y: 1080}, {X: 3840, Y: 2160}} {
		for _, part := range []image.Rectangle{image.Rect(0, 0, 40, 24), image.Rect(0, 0, 80, 4), image.Rect(0, 0, 7, 45)} { // in 16 px tiles
			refs, key, source := changeFixture(t, size)
			scale := size.X / key.width
			if size.X%key.width != 0 {
				scale = 1
			}
			area := image.Rect(0, 0, part.Dx()*diffTile*scale, part.Dy()*diffTile*scale).Intersect(source.Rect)
			for area.Dx()*area.Dy()*10 > size.X*size.Y {
				area.Max.Y = area.Max.Y * 9 / 10
			}
			fillRect(source, area, color.RGBA{10, 90, 10, 255})
			plan := refs.planChange(key, "before", "after", source, shrink(source), nil)
			if plan.Change == frameMajor {
				continue
			}
			full, tokens := claudeTokens(image.Pt(key.width, key.height)), claudeTokens(plan.Image.Rect.Size())
			t.Logf("%v changed %v: crop %v, %d of %d tokens", size, plan.Changed, plan.Image.Rect.Size(), tokens, full)
			if plan.Change != frameMinor || tokens*10 > full*6 || max(plan.Image.Rect.Dx(), plan.Image.Rect.Dy()) > v2DefaultMaxEdge {
				t.Errorf("%v: %s crop %v costs %d of %d tokens", size, plan.Change, plan.Image.Rect.Size(), tokens, full)
			}
		}
	}
}
