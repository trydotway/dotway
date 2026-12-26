//go:build windows

package computer

import (
	"context"
	xd "golang.org/x/image/draw"
	"golang.org/x/sys/windows"
	"image"
	"image/draw"
	"maps"
	"unsafe"
)

// Only the Agent's own registered badge can trigger this branch. Keep normal
// display recordings, local Stop and the rest of the full-display image intact.
func toolBadgeBounds(screen image.Rectangle) (map[uintptr]image.Rectangle, error) {
	var err error
	bounds := make(map[uintptr]image.Rectangle)
	goldenStates.Range(func(k, v any) bool {
		state := v.(*goldenWindowState)
		if state.lease == nil && !state.pointer {
			return true
		} // the passive glass lies inside its primary
		hwnd := k.(uintptr)
		if visible, _, _ := goldenVisible.Call(hwnd); visible == 0 {
			return true
		}
		reg := state.registration
		var pid uint32
		tid, _, _ := windowThreadProcess.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		r := goldenBounds(hwnd)
		if tid == 0 || pid != windows.GetCurrentProcessId() || !reg.matches(hwnd, Window{PID: int(pid), WindowID: windowHandleID(hwnd, pid, tid)}, windowsClassName(hwnd)) || r.Empty() {
			err = ErrWindowChanging
			return false
		}
		if patch := r.Inset(-2).Intersect(screen); !patch.Empty() {
			bounds[hwnd] = patch
		}
		return true
	})
	return bounds, err
}

func replaceBadgePixels(ctx context.Context, img *image.RGBA, screen image.Rectangle, windowsBefore map[uintptr]image.Rectangle) error {
	// Render only the intersecting rectangle using the same bounded compositor
	// as scoped observations. Never unmask protected or uncontrollable content.
	// One picture for all of them, because every one asks the same programs to
	// draw themselves again. Only the patches of it are used.
	var all image.Rectangle
	for _, r := range windowsBefore {
		all = all.Union(r)
	}
	behind, err := (winDesktop{}).CaptureScoped(WithCaptureReport(ctx, &CaptureReport{}), all, func(w Window) bool { return w.Controllable })
	if err != nil {
		return err
	}
	for _, r := range windowsBefore {
		rel := r.Sub(screen.Min)
		w, h := img.Rect.Dx(), img.Rect.Dy()
		dst := image.Rect(rel.Min.X*w/screen.Dx(), rel.Min.Y*h/screen.Dy(), (rel.Max.X*w+screen.Dx()-1)/screen.Dx(), (rel.Max.Y*h+screen.Dy()-1)/screen.Dy())
		xd.BiLinear.Scale(img, dst, behind, r.Sub(all.Min).Add(behind.Bounds().Min), draw.Src, nil)
	}
	after, err := toolBadgeBounds(screen)
	if err != nil || !maps.Equal(windowsBefore, after) {
		return ErrWindowChanging
	}
	return ctx.Err()
}
