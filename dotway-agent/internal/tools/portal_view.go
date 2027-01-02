package tools

import (
	"context"
	"image"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"dotway.dev/agent/internal/computer"
)

const (
	portalInk         = 40   // grey steps that a person sees at once; a hover changes less
	portalPlaceWidth  = 96   // the place of a click, in pixels
	portalPlaceHeight = 40   //
	portalPlaceChange = 0.55 // of its ink: a frame around a button may come or go, other words not
	portalPlaceFew    = 24   // a caret or a cursor
	portalShade       = 60   // another background
	portalAllChange   = 0.60 // of the display: another window or page
	portalKeysChange  = 0.25 // keys have no place to compare, so less may change
	portalTile        = 32
)

// portalView is what the AI saw last, as grey values in memory only. It takes
// the part of the window identity that other systems give.
type portalView struct {
	badges atomic.Int64        // how often a badge took the keyboard focus
	taker  computer.FocusLease // the last one that did

	mu    sync.Mutex
	seen  *portalSight
	focus portalFocus

	parked *parkedInput  // see portal_session.go
	ending chan struct{} // closed when the end of a session by the desktop is settled
}

type portalSight struct {
	owner   desktopActor
	gray    *image.Gray
	known   image.Rectangle // the pixels that were shown
	display image.Rectangle
	space   *coordinateSpace
	at      time.Time
}

// portalFocus is where the AI clicked last, so that keys may follow.
type portalFocus struct {
	owner desktopActor
	badge int64 // a badge that opened since then has the keyboard now
	at    time.Time
}

// of returns what this AI saw, if that is not too long ago.
func (p *portalView) of(ctx context.Context) *portalSight {
	owner, ok := desktopScope(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	if !ok || p.seen == nil || p.seen.owner != owner || time.Since(p.seen.at) > portalViewLimit {
		return nil
	}
	return p.seen
}

func (p *portalView) clicked(ctx context.Context, badge int64) {
	owner, _ := desktopScope(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.focus = portalFocus{owner: owner, badge: badge, at: time.Now()}
}

func (p *portalView) focused(owner desktopActor, badge int64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.focus.owner == owner && p.focus.badge == badge && !p.focus.at.IsZero()
}

func (v *visionRuntime) badgeOpened() { v.portal.badges.Add(1) }

// shown counts the badge of a call if it took the keyboard. One above all windows
// does not, but it can become an ordinary window later. The caller holds the lock
// of the presentations.
func (p *portalView) shown(lease computer.ControlLease, opened bool) {
	f, tells := lease.(computer.FocusLease)
	switch {
	case !tells && opened:
	case tells && f.TookFocus() && f != p.taker:
		p.taker = f
	default:
		return
	}
	p.badges.Add(1)
}

func (v *visionRuntime) forgetPortalView() {
	v.portal.mu.Lock()
	defer v.portal.mu.Unlock()
	if v.portal.seen != nil {
		clear(v.portal.seen.gray.Pix)
	}
	v.portal.seen, v.portal.focus = nil, portalFocus{}
}

// sawPart remembers what a picture showed to the AI. shown is the part of the
// display in it, in places of the desktop.
func (v *visionRuntime) sawPart(ctx context.Context, img image.Image, display, shown image.Rectangle, space *coordinateSpace) {
	owner, ok := desktopScope(ctx)
	if !ok || display.Empty() || shown.Empty() || !shown.In(display) {
		return
	}
	part := grayOf(img)
	size := part.Rect.Size()
	if shown != display && size != shown.Size() {
		return // a scaled display: no input there anyway
	}
	p := &v.portal
	p.mu.Lock()
	defer p.mu.Unlock()
	next := &portalSight{owner: owner, display: display, space: space, at: time.Now()}
	if shown == display {
		next.gray, next.known = part, part.Rect
	} else {
		at := shown.Sub(display.Min)
		next.gray, next.known = image.NewGray(image.Rectangle{Max: display.Size()}), at
		// Parts of an older picture still count for their places.
		if old := p.seen; old != nil && old.owner == owner && old.display == display && old.gray.Rect == next.gray.Rect && time.Since(old.at) <= portalViewLimit {
			copy(next.gray.Pix, old.gray.Pix)
			if next.known, next.at = old.known.Union(at), old.at; old.known.Empty() || !old.known.Eq(next.gray.Rect) {
				next.known, next.at = at, time.Now()
			}
		}
		for y := range size.Y {
			copy(next.gray.Pix[next.gray.PixOffset(at.Min.X, at.Min.Y+y):][:size.X], part.Pix[part.PixOffset(0, y):][:size.X])
		}
	}
	if p.seen != nil {
		clear(p.seen.gray.Pix)
	}
	p.seen = next
}

func grayOf(img image.Image) *image.Gray {
	rgba := toRGBA(img)
	b := rgba.Rect
	out := image.NewGray(b)
	for y := range b.Dy() {
		from, to := rgba.Pix[y*rgba.Stride:], out.Pix[y*out.Stride:]
		for x := range b.Dx() {
			p := from[4*x : 4*x+3 : 4*x+3]
			to[x] = uint8((299*int(p[0]) + 587*int(p[1]) + 114*int(p[2])) / 1000)
		}
	}
	return out
}

func far(a, b uint8) bool {
	if a < b {
		a, b = b, a
	}
	return a-b > portalInk
}

// samePlace compares the surroundings of a click. Writing and lines count, not
// the empty background, so that a dialog in the same colour is noticed.
func samePlace(before, now *image.Gray, at image.Point) bool {
	size := image.Pt(portalPlaceWidth, portalPlaceHeight)
	area := image.Rectangle{Min: at.Sub(size.Div(2)), Max: at.Add(size.Div(2))}.Intersect(before.Rect).Intersect(now.Rect)
	if area.Empty() {
		return false
	}
	a, b := shade(before, area), shade(now, area)
	if max(a, b)-min(a, b) > portalShade {
		return false
	}
	ink, changed := 0, 0
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			// A button under the pointer has another shade, and the same words.
			p, q := int(before.Pix[before.PixOffset(x, y)])-int(a), int(now.Pix[now.PixOffset(x, y)])-int(b)
			if abs(p) > portalInk || abs(q) > portalInk {
				ink++
			}
			if abs(p-q) > portalInk {
				changed++
			}
		}
	}
	return changed <= portalPlaceFew || float64(changed) <= portalPlaceChange*float64(ink)
}

// shade is the median grey of a part.
func shade(g *image.Gray, area image.Rectangle) uint8 {
	values := make([]uint8, 0, area.Dx()*area.Dy())
	for y := area.Min.Y; y < area.Max.Y; y++ {
		values = append(values, g.Pix[g.PixOffset(area.Min.X, y):][:area.Dx()]...)
	}
	slices.Sort(values)
	return values[len(values)/2]
}

// changedPart is the share of the tiles that look different.
func changedPart(before, now *image.Gray, known image.Rectangle) float64 {
	known = known.Intersect(before.Rect).Intersect(now.Rect)
	tiles, changed := 0, 0
	for top := known.Min.Y; top < known.Max.Y; top += portalTile {
		for left := known.Min.X; left < known.Max.X; left += portalTile {
			tile := image.Rect(left, top, left+portalTile, top+portalTile).Intersect(known)
			tiles++
			n := 0
			for y := tile.Min.Y; y < tile.Max.Y; y += 2 {
				for x := tile.Min.X; x < tile.Max.X; x += 2 {
					if far(before.Pix[before.PixOffset(x, y)], now.Pix[now.PixOffset(x, y)]) {
						n++
					}
				}
			}
			if 4*n*20 > tile.Dx()*tile.Dy() { // more than a twentieth
				changed++
			}
		}
	}
	if tiles == 0 {
		return 1
	}
	return float64(changed) / float64(tiles)
}

// ready checks the place of a click, or where keys go, against what the AI saw.
func (r *portalRun) ready(places ...image.Point) error {
	view := r.v.portal.of(r.ctx)
	if view == nil {
		return errNoPicture
	}
	if len(places) == 0 && r.focus {
		return nil // a click of this batch
	}
	if r.now == nil {
		img, display, err := r.v.portalPicture(r.ctx, nil)
		if err != nil {
			return err
		}
		r.now, r.nowDisplay = grayOf(img), display
		clearPicture(img)
	}
	now := r.now
	switch {
	case r.nowDisplay != r.display:
		return errOtherDisplay
	case now.Rect.Size() != r.nowDisplay.Size():
		return errScaledDisplay
	case r.nowDisplay != view.display || now.Rect != view.gray.Rect:
		return errPlaceChanged
	}
	changed := changedPart(view.gray, now, view.known)
	if len(places) == 0 {
		if !r.v.portal.focused(view.owner, r.badge) || changed > portalKeysChange {
			return errKeysNowhere
		}
		return nil
	}
	for _, p := range places {
		if !p.In(r.nowDisplay) {
			return outsideShare(p)
		}
		at := p.Sub(r.nowDisplay.Min)
		if !at.In(view.known) || changed > portalAllChange || !samePlace(view.gray, now, at) {
			return errPlaceChanged
		}
	}
	return nil
}
