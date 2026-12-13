//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

const maxX11AppWindows = 256

func (x11) OpenApp(ctx context.Context, app string) error {
	_, err := (x11{}).LaunchApp(ctx, app)
	return err
}

func (d x11) Activate(ctx context.Context, target AppTarget) (Window, error) {
	return d.activate(ctx, target, nil)
}

func (d x11) ActivateScoped(ctx context.Context, target AppTarget, authorize func(Window) error) (Window, error) {
	if authorize == nil {
		return Window{}, ErrScopeDenied
	}
	return d.activate(ctx, target, authorize)
}

func (d x11) activate(ctx context.Context, target AppTarget, authorize func(Window) error) (Window, error) {
	// When the caller supplied an installed application name, retain the exact
	// XDG entry instead of reducing it to only the launcher executable scope.
	// Some entries use a same-package launcher wrapper whose runtime GUI owns a
	// different executable (for example soffice -> soffice.bin). Matching that
	// case still requires the entry's StartupWMClass and same install directory.
	var resolved *resolvedDesktopApp
	if target.WindowID == "" && target.ScopeID == "" && target.App != "" {
		if app, err := resolveLinuxDesktopApp(ctx, target.App, defaultLinuxDesktopConfig()); err == nil {
			resolved = &app
		} else if authorize != nil && !errors.Is(err, ErrAppNotFound) {
			return Window{}, err
		}
	}

	x, err := openX(ctx)
	if err != nil {
		return Window{}, err
	}
	defer x.close()

	windows, err := x.appWindows()
	if err != nil {
		return Window{}, err
	}
	for _, id := range windows {
		if err := ctx.Err(); err != nil {
			return Window{}, err
		}
		w, err := x.describeWindow(id)
		if err != nil || w.PID <= 0 || w.ProcessName == "" || w.ScopeID == "" {
			continue
		}
		matches := x11AppTargetMatches(target, w)
		if resolved != nil {
			matches = x.x11ResolvedDesktopAppMatches(id, *resolved, w)
		}
		if !matches {
			continue
		}
		if authorize != nil {
			if !w.Controllable {
				return Window{}, ErrUncontrollableWindow
			}
			if err := authorize(w); err != nil {
				return Window{}, err
			}
		}
		if err := x.requestActiveWindow(id); err != nil {
			return Window{}, err
		}
		deadline := time.Now().Add(800 * time.Millisecond)
		for time.Now().Before(deadline) {
			if err := ctx.Err(); err != nil {
				return Window{}, errors.Join(ErrActivationEffect, err)
			}
			active, err := x.activeWindowID()
			if err == nil && active == id {
				current, err := x.describeWindow(id)
				if err != nil {
					return Window{}, errors.Join(ErrActivationEffect, err)
				}
				if authorize != nil {
					if !SameSemanticWindow(w, current) {
						return Window{}, errors.Join(ErrActivationEffect, ErrScopeDenied)
					}
					if err := authorize(current); err != nil {
						return Window{}, errors.Join(ErrActivationEffect, err)
					}
				}
				return current, nil
			}
			if err := wait(ctx, 25*time.Millisecond); err != nil {
				return Window{}, errors.Join(ErrActivationEffect, err)
			}
		}
		return Window{}, errors.Join(ErrActivationEffect, ErrActivationDenied)
	}
	return Window{}, ErrAppNotFound
}

func (x11) OpenScoped(ctx context.Context, app string, allow func(string) bool) (string, error) {
	if allow == nil {
		return "", ErrScopeDenied
	}
	resolved, err := resolveLinuxDesktopApp(ctx, app, defaultLinuxDesktopConfig())
	if err != nil {
		return "", err
	}
	return launchApprovedApp(ctx, resolved, allow, startResolvedExecutable)
}

func x11AppTargetMatches(target AppTarget, w Window) bool {
	switch {
	case target.WindowID != "":
		return w.WindowID == target.WindowID
	case target.ScopeID != "":
		return w.ScopeID == target.ScopeID
	case target.App != "":
		name := strings.ToLower(strings.TrimSpace(target.App))
		process := strings.ToLower(w.ProcessName)
		return process == name || strings.TrimSuffix(process, ".bin") == name
	default:
		return false
	}
}

func (x *xClient) x11ResolvedDesktopAppMatches(window xproto.Window, app resolvedDesktopApp, w Window) bool {
	if w.ScopeID == app.Identity {
		return true
	}
	if app.StartupWMClass == "" || w.PID <= 0 || w.ScopeID == "" {
		return false
	}
	raw, err := x.property(window, "WM_CLASS", xproto.AtomString, 64)
	if err != nil {
		return false
	}
	instance, class, ok := parseX11WMClass(raw)
	if !ok {
		return false
	}
	executable, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(w.PID), "exe"))
	if err != nil || !filepath.IsAbs(executable) || strings.HasSuffix(executable, " (deleted)") {
		return false
	}
	return linuxDesktopRuntimeMatches(app, instance, class, filepath.Clean(executable), w.ScopeID)
}

func parseX11WMClass(raw []byte) (string, string, bool) {
	parts := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

func linuxDesktopRuntimeMatches(app resolvedDesktopApp, instance, class, runtimePath, runtimeScope string) bool {
	if app.Path == "" || app.StartupWMClass == "" || runtimePath == "" || runtimeScope == "" {
		return false
	}
	if !strings.EqualFold(app.StartupWMClass, instance) && !strings.EqualFold(app.StartupWMClass, class) {
		return false
	}
	runtimePath = filepath.Clean(runtimePath)
	if ScopeIdentity("x11", runtimePath) != runtimeScope {
		return false
	}
	return filepath.Dir(runtimePath) == filepath.Dir(filepath.Clean(app.Path))
}

func (x *xClient) appWindows() ([]xproto.Window, error) {
	if value, err := x.property(x.root, "_NET_CLIENT_LIST_STACKING", xproto.AtomWindow, maxX11AppWindows); err == nil && len(value) > 0 {
		if len(value)%4 != 0 || len(value)/4 > maxX11AppWindows {
			return nil, ErrUnavailable
		}
		out := make([]xproto.Window, 0, len(value)/4)
		for i := 0; i < len(value); i += 4 {
			id := xproto.Window(xgb.Get32(value[i : i+4]))
			if id > 1 && id != x.root {
				out = append(out, id)
			}
		}
		// Stacking is bottom-to-top; prefer the topmost matching window.
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
		return out, nil
	}
	tree, err := xproto.QueryTree(x.conn, x.root).Reply()
	if err != nil || tree == nil || len(tree.Children) > maxX11AppWindows {
		return nil, ErrUnavailable
	}
	out := append([]xproto.Window(nil), tree.Children...)
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

func (x *xClient) activeWindowID() (xproto.Window, error) {
	value, err := x.property(x.root, "_NET_ACTIVE_WINDOW", xproto.AtomWindow, 1)
	if err != nil {
		return 0, err
	}
	if len(value) == 4 {
		if window := xproto.Window(xgb.Get32(value)); window != 0 {
			return window, nil
		}
	}
	focus, err := xproto.GetInputFocus(x.conn).Reply()
	if err != nil {
		return 0, err
	}
	return focus.Focus, nil
}

func (x *xClient) requestActiveWindow(window xproto.Window) error {
	atom, err := x.atom("_NET_ACTIVE_WINDOW", false)
	if err != nil || atom == 0 {
		return ErrActivationDenied
	}
	event := xproto.ClientMessageEvent{
		Format: 32,
		Window: window,
		Type:   atom,
		Data: xproto.ClientMessageDataUnionData32New([]uint32{
			2, // source indication: pager/application launcher
			xproto.TimeCurrentTime,
			0, 0, 0,
		}),
	}
	mask := uint32(xproto.EventMaskSubstructureRedirect | xproto.EventMaskSubstructureNotify)
	if err := xproto.SendEventChecked(x.conn, false, x.root, mask, string(event.Bytes())).Check(); err != nil {
		return ErrActivationDenied
	}
	return nil
}
