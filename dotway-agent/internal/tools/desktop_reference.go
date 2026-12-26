package tools

import (
	"image"
	"sync"
	"time"
)

// Reference frames for if_changed_from (Spec012 FR-012-016). Like
// desktop_diff.go this is a library until T012-021 and T012-022 wire it in.

const (
	maxReferencesPerOwner = 2
	maxReferences         = 4
	referenceIdle         = time.Minute
)

// referenceKey is everything that must still match before an earlier frame may
// be compared with a new one.
type referenceKey struct {
	binding       desktopObservationBinding
	mode          string
	target        image.Rectangle // captured screen rectangle
	window        string          // window identity, empty for display and region
	width, height int             // frame size after resize
}

type referenceFrame struct {
	key    referenceKey
	hash   string
	pixels *image.RGBA // private copy, never pooled
	used   time.Time
}

// referenceFrames holds the last image sent per target, in memory only. The
// zero value is ready for use.
type referenceFrames struct {
	mu     sync.Mutex
	frames []*referenceFrame // least recently used first
	epoch  uint64            // advanced by every clear
	expiry *time.Timer
}

// ticket must be taken before the capture starts. A put with an older ticket is
// dropped, so a capture that was running when Local Stop cleared the store
// cannot bring its pixels back.
func (r *referenceFrames) ticket() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.epoch
}

// put keeps a copy of a frame that was sent to its caller and reports whether
// it did. It replaces the caller's earlier frame of the same target.
func (r *referenceFrames) put(ticket uint64, key referenceKey, hash string, frame *image.RGBA) bool {
	if !key.usable() || hash == "" || frame == nil || frame.Rect != image.Rect(0, 0, key.width, key.height) {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if ticket != r.epoch {
		return false
	}
	now := time.Now()
	r.dropLocked(func(f *referenceFrame) bool {
		return f.key == key || f.stale(key.binding, now)
	})
	owned := 0
	for _, f := range r.frames {
		if f.key.binding.owner == key.binding.owner {
			owned++
		}
	}
	if owned >= maxReferencesPerOwner {
		r.dropOldestLocked(func(f *referenceFrame) bool { return f.key.binding.owner == key.binding.owner })
	}
	if len(r.frames) >= maxReferences {
		r.dropOldestLocked(func(*referenceFrame) bool { return true })
	}
	pixels := image.NewRGBA(frame.Rect)
	for y := range key.height {
		copy(pixels.Pix[y*pixels.Stride:][:key.width*4], frame.Pix[y*frame.Stride:])
	}
	r.frames = append(r.frames, &referenceFrame{key: key, hash: hash, pixels: pixels, used: now})
	r.scheduleLocked(now)
	return true
}

// diff compares a new frame with the reference the caller named. Without a
// usable reference the result is frameUnknown, which means: send the image.
// The comparison runs under the lock so that a clear never zeroes pixels that
// are being read; it takes a few milliseconds at most.
func (r *referenceFrames) diff(key referenceKey, hash string, frame *image.RGBA, mask []image.Rectangle) frameDiff {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	r.dropLocked(func(f *referenceFrame) bool { return f.stale(key.binding, now) })
	for i, f := range r.frames {
		if f.key != key || f.hash != hash || !key.usable() {
			continue
		}
		f.used = now
		r.frames = append(append(r.frames[:i:i], r.frames[i+1:]...), f)
		r.scheduleLocked(now)
		return diffFrames(f.pixels, frame, mask)
	}
	return frameDiff{Change: frameUnknown}
}

// clear zeroes and drops every frame before it returns.
func (r *referenceFrames) clear() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.epoch++
	r.dropLocked(func(*referenceFrame) bool { return true })
}

// clearOwner does the same for one actor and device. It also voids the tickets
// of other callers, whose next observation is then an ordinary image.
func (r *referenceFrames) clearOwner(owner desktopActor) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.epoch++
	r.dropLocked(func(f *referenceFrame) bool { return f.key.binding.owner == owner })
}

// usable refuses callers without a verified identity or a live session, as the
// watcher does.
func (k referenceKey) usable() bool {
	return k.binding.owner.actor != "" && k.binding.owner.device != "" &&
		k.binding.session != nil && !signalled(k.binding.session)
}

// stale reports frames that can never match again: idle ones, those of an ended
// session, and those the same owner made under an earlier revision or scope.
func (f *referenceFrame) stale(current desktopObservationBinding, now time.Time) bool {
	return now.Sub(f.used) >= referenceIdle || !f.key.usable() ||
		f.key.binding.owner == current.owner && !sameObservationBinding(f.key.binding, current)
}

func (r *referenceFrames) dropLocked(drop func(*referenceFrame) bool) {
	kept := r.frames[:0]
	for _, f := range r.frames {
		if drop(f) {
			clear(f.pixels.Pix)
			f.pixels = nil
			continue
		}
		kept = append(kept, f)
	}
	clear(r.frames[len(kept):])
	r.frames = kept
	if len(kept) == 0 && r.expiry != nil {
		r.expiry.Stop()
		r.expiry = nil
	}
}

func (r *referenceFrames) dropOldestLocked(match func(*referenceFrame) bool) {
	done := false
	r.dropLocked(func(f *referenceFrame) bool {
		if done || !match(f) {
			return false
		}
		done = true
		return true
	})
}

// scheduleLocked arms one timer for the frame that has been idle longest, so an
// abandoned screenshot is zeroed even if no further call arrives.
func (r *referenceFrames) scheduleLocked(now time.Time) {
	if r.expiry != nil {
		r.expiry.Stop()
		r.expiry = nil
	}
	if len(r.frames) > 0 {
		r.expiry = time.AfterFunc(r.frames[0].used.Add(referenceIdle).Sub(now), r.expire)
	}
}

func (r *referenceFrames) expire() {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	r.dropLocked(func(f *referenceFrame) bool { return now.Sub(f.used) >= referenceIdle || !f.key.usable() })
	r.scheduleLocked(now)
}
