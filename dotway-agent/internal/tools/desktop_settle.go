package tools

import (
	"context"
	"errors"
	"image"
	"time"

	"dotway.dev/agent/internal/computer"
)

type settleOptions struct {
	Min, Stable, Timeout, Interval time.Duration
	// Reacted is enough standing still after the window has changed, for a step
	// whose next one waits for its own target. 0 asks for Stable always.
	Reacted time.Duration
}

var defaultSettle = settleOptions{Min: 30 * time.Millisecond, Stable: 120 * time.Millisecond, Timeout: 1500 * time.Millisecond, Interval: 40 * time.Millisecond}

func (o settleOptions) enabled() bool { return o.Timeout > 0 }

// fixed reports a plain wait of Min (stable_ms 0). It looks at no pixels, so a
// caller can keep the pace of a game or an animation that never stands still.
func (o settleOptions) fixed() bool { return o.enabled() && o.Stable == 0 }

type settleResult struct {
	Settled, Changed bool
	FocusMoved       bool
	Elapsed          time.Duration
	Signal           string
	ChangedRect      image.Rectangle
	Window           computer.Window
	// sample is the last frame sample compared against the baseline.
	sample settleSample
}

func (r settleResult) toMap() map[string]any {
	signal := r.Signal
	if signal == "" {
		signal = "hash"
	}
	result := map[string]any{
		"settled": r.Settled, "changed": r.Changed, "settle_ms": r.Elapsed.Milliseconds(), "signal": signal,
	}
	if !r.ChangedRect.Empty() {
		result["changed_rect"] = computer.BoundsOf(r.ChangedRect)
	}
	return result
}

type settleSample struct {
	rect              image.Rectangle
	windowID, scopeID string
	grid              thumbGrid
}

func (a settleSample) comparable(b settleSample) bool {
	return !a.rect.Empty() && a.rect == b.rect && a.windowID == b.windowID && a.scopeID == b.scopeID
}

func (a settleSample) changedRect(b settleSample) image.Rectangle {
	if !a.comparable(b) {
		return image.Rectangle{}
	}
	var changed image.Rectangle
	width, height := a.rect.Dx(), a.rect.Dy()
	for index, previous := range a.grid {
		if previous == b.grid[index] {
			continue
		}
		x, y := index%thumbWidth, index/thumbWidth
		cell := image.Rect(x*width/thumbWidth, y*height/thumbHeight,
			((x+1)*width+thumbWidth-1)/thumbWidth, ((y+1)*height+thumbHeight-1)/thumbHeight)
		changed = changed.Union(cell.Add(a.rect.Min))
	}
	return changed.Intersect(a.rect)
}

// sampleSettledWindow summarizes pixels after the capture scope guard.
func (v *visionRuntime) sampleSettledWindow(ctx context.Context, window computer.Window) (settleSample, error) {
	rect := v.desktopCaptureRect(ctx, window)
	if rect.Empty() {
		return settleSample{}, errors.New("window has no visible area")
	}
	img, err := v.capturePixels(ctx, &rect, false)
	if err != nil {
		return settleSample{}, err
	}
	return settleSample{rect: rect, windowID: window.WindowID, scopeID: window.ScopeID, grid: sampleThumb(img)}, nil
}

// settle waits until the foreground in-scope window stops changing. It never
// sends input. A focus move outside the scope ends the wait immediately.
func (v *visionRuntime) settle(ctx context.Context, inScope func(computer.Window) bool, baseline settleSample, opts settleOptions) (settleResult, error) {
	start := time.Now()
	result := settleResult{}
	var watch computer.DamageWatch
	var watchWindowID string
	closeWatch := func() {
		if watch != nil {
			_ = watch.Close()
			watch = nil
			watchWindowID = ""
		}
	}
	defer closeWatch()
	if err := sleepCtx(ctx, opts.Min); err != nil {
		return result, err
	}
	last, lastChange := settleSample{}, time.Now()
	// changing waits out a foreground window that is being replaced, such
	// as a dialog the action just closed. It reports false when the wait
	// should end, with the result as it stands.
	changing := func() (bool, error) {
		result.Window = computer.Window{}
		if time.Since(start) >= opts.Timeout {
			result.Elapsed = time.Since(start)
			return false, nil
		}
		return true, sleepCtx(ctx, max(opts.Interval, 10*time.Millisecond))
	}
	for {
		window, err := v.backend.ActiveWindow(ctx)
		if errors.Is(err, computer.ErrWindowChanging) {
			again, err := changing()
			if err != nil || !again {
				return result, err
			}
			continue
		}
		if err != nil {
			return result, err
		}
		result.Window = window
		if watch != nil && watchWindowID != window.WindowID {
			closeWatch()
		}
		if !inScope(window) {
			result.FocusMoved = true
			result.Elapsed = time.Since(start)
			return result, nil
		}
		sample, err := v.sampleSettledWindow(ctx, window)
		if err != nil {
			// The sampled window may have vanished after it was read, or the
			// window stack moved under the capture (a dialog closing).
			if now, nowErr := v.backend.ActiveWindow(ctx); errors.Is(err, computer.ErrWindowChanging) ||
				errors.Is(nowErr, computer.ErrWindowChanging) || (nowErr == nil && now.WindowID != window.WindowID) {
				again, err := changing()
				if err != nil || !again {
					return result, err
				}
				continue
			}
			return result, err
		}
		result.sample = sample
		if !baseline.rect.Empty() {
			result.Changed = sample != baseline
			result.ChangedRect = baseline.changedRect(sample)
		}
		now := time.Now()
		if sample != last {
			last, lastChange = sample, now
		} else if still := now.Sub(lastChange); still >= opts.Stable || opts.Reacted > 0 && result.Changed && still >= opts.Reacted {
			result.Settled = true
			result.Elapsed = time.Since(start)
			return result, nil
		}
		if now.Sub(start) >= opts.Timeout {
			result.Elapsed = time.Since(start)
			return result, nil
		}
		if provider, ok := v.backend.(computer.DamageWatchProvider); ok {
			if watch == nil {
				if opened, err := provider.StartDamageWatch(ctx, window); err == nil && opened != nil {
					watch, watchWindowID = opened, window.WindowID
				}
			}
			if watch != nil {
				if _, err := watch.Wait(ctx, opts.Interval); err == nil {
					result.Signal = watch.Signal()
					if result.Signal == "" {
						result.Signal = "native"
					}
					continue
				}
				closeWatch()
			}
		}
		if waiter, ok := v.backend.(computer.DamageWaiter); ok {
			if _, err := waiter.WaitForDamage(ctx, window, opts.Interval); err == nil {
				result.Signal = "xdamage"
				continue
			}
		}
		if err := sleepCtx(ctx, opts.Interval); err != nil {
			return result, err
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// interpolateDrag returns evenly spaced points from a to b (inclusive).
func interpolateDrag(a, b image.Point, steps int) []image.Point {
	if steps < 2 {
		steps = 2
	}
	points := make([]image.Point, 0, steps)
	for i := 0; i < steps; i++ {
		points = append(points, image.Pt(a.X+(b.X-a.X)*i/(steps-1), a.Y+(b.Y-a.Y)*i/(steps-1)))
	}
	return points
}
