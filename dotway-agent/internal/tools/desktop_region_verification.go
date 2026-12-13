package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"time"

	"dotway.dev/agent/internal/computer"
)

type regionVerification struct {
	window computer.Window
	rect   image.Rectangle
	hash   string
}

func fingerprintRegion(img image.Image) string {
	pixels := toRGBA(img)
	h := sha256.New()
	for y := 0; y < pixels.Rect.Dy(); y++ {
		start := y * pixels.Stride
		_, _ = h.Write(pixels.Pix[start : start+pixels.Rect.Dx()*4])
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (r *v2Run) readRegion(ctx context.Context, window computer.Window, rect image.Rectangle) (string, error) {
	if !rect.In(r.v.desktopCaptureRect(ctx, window)) {
		return "", errOutsideScopedWindow
	}
	current, err := r.v.scopedForeground(ctx)
	if err != nil {
		return "", err
	}
	if !r.inScope(current) || current.WindowID != window.WindowID || current.Bounds != window.Bounds {
		return "", errDesktopFocusChanged
	}
	image, err := r.v.capturePixels(ctx, &rect, true)
	if err != nil {
		return "", err
	}
	current, err = r.v.scopedForeground(ctx)
	if err != nil {
		return "", err
	}
	if !r.inScope(current) || current.WindowID != window.WindowID || current.Bounds != window.Bounds {
		return "", errDesktopFocusChanged
	}
	return fingerprintRegion(image), nil
}

func (r *v2Run) prepareRegionVerification(i int, action map[string]any, started time.Time) bool {
	kind, value, _ := parseCondition(action["verify"], false)
	if kind != "region_changed" {
		return true
	}
	window, err := r.precheck()
	if err != nil {
		return r.blockedFromPrecheck(i, err, started, false)
	}
	rect := value.(image.Rectangle)
	hash, err := r.readRegion(r.ctx, window, rect)
	if err != nil {
		return r.blockedFromPrecheck(i, err, started, false)
	}
	r.verifyRegion = &regionVerification{window: window, rect: rect, hash: hash}
	return true
}

func (r *v2Run) currentSpace(window computer.Window) *spaceRecord {
	rec := r.v.space
	if rec == nil || rec.scope != r.scope || rec.owner != r.actor() ||
		rec.windowID != window.WindowID || rec.generation != r.generation ||
		(rec.window != computer.Bounds{} && rec.window != window.Bounds) ||
		(r.v.scoped(r.ctx) && rec.generation != r.v.scopes.Generation()) {
		return nil
	}
	return rec
}

func (r *v2Run) verifyChangedRegion(window computer.Window, rect image.Rectangle) bool {
	var reference string
	if baseline := r.verifyRegion; baseline != nil && baseline.rect == rect &&
		baseline.window.WindowID == window.WindowID && baseline.window.Bounds == window.Bounds {
		reference = baseline.hash
	} else if rec := r.currentSpace(window); rec != nil && rec.observe.Mode == "region" && rec.observe.Region == rect {
		reference = rec.regionHash
	}
	if reference == "" {
		return false
	}
	hash, err := r.readRegion(r.ctx, window, rect)
	return err == nil && hash != reference
}

func (r *v2Run) verifyChangedImage(window computer.Window, reference string) bool {
	rec := r.currentSpace(window)
	if rec == nil || rec.hash != reference ||
		(rec.observe.Mode != "window" && rec.observe.Mode != "thumb" && rec.regionHash == "") {
		return false
	}
	frame, after, err := r.observeFrame(rec.observe, false)
	return err == nil && frame != nil && after.WindowID == window.WindowID &&
		after.Bounds == window.Bounds && frame.hash != reference
}

func (r *v2Run) waitForRegionChange(ctx context.Context, rect image.Rectangle) error {
	window, err := r.precheck()
	if err != nil {
		return err
	}
	reference, err := r.readRegion(ctx, window, rect)
	if err != nil {
		return err
	}
	for {
		if err := sleepCtx(ctx, 50*time.Millisecond); err != nil {
			return err
		}
		hash, err := r.readRegion(ctx, window, rect)
		if err != nil {
			return err
		}
		if hash != reference {
			return nil
		}
	}
}
