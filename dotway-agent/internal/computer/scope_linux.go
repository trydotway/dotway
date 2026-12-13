//go:build linux && !android

package computer

import (
	"context"
	"image"
	"math"

	"github.com/jezek/xgb/xproto"
)

// WindowAt resolves only the X11 resource under an explicit desktop point.
// It does not capture pixels and does not imply that scoped capture is
// available. X-Resource ownership and the local executable identity are
// revalidated by describeWindow before the result can participate in scope
// checks.
func (x11) WindowAt(ctx context.Context, p image.Point) (Window, error) {
	if p.X < math.MinInt16 || p.X > math.MaxInt16 || p.Y < math.MinInt16 || p.Y > math.MaxInt16 {
		return Window{}, ErrScopeDenied
	}
	x, err := openX(ctx)
	if err != nil {
		return Window{}, err
	}
	defer x.close()
	reply, err := xproto.TranslateCoordinates(x.conn, x.root, x.root, int16(p.X), int16(p.Y)).Reply()
	if err != nil || reply == nil || reply.Child <= 1 || reply.Child == x.root {
		return Window{}, ErrScopeDenied
	}
	// Under a reparenting window manager the root child is the frame, owned
	// by the window manager. Scope is decided by the managed client below it;
	// the point must still fall inside that client's own rectangle.
	client := x.x11ClientWindow(reply.Child)
	w, err := x.describeWindow(client)
	if err != nil {
		return Window{}, err
	}
	if !w.Controllable || w.ScopeID == "" || w.RootOwnerID == "" {
		return Window{}, ErrUncontrollableWindow
	}
	// Panels/docks and desktop windows belong to the desktop shell, like
	// the Windows taskbar: never an input target (FR-045).
	if x.x11DockOrDesktop(x11StackItem{top: reply.Child, client: client}, x.x11ShellTypeAtoms()) {
		return Window{}, ErrUncontrollableWindow
	}
	rect := image.Rect(w.X, w.Y, w.X+w.Width, w.Y+w.Height)
	if !p.In(rect) {
		return Window{}, ErrScopeDenied
	}
	return w, nil
}
