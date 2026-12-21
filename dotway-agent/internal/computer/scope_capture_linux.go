//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"time"

	"github.com/jezek/xgb/composite"
	"github.com/jezek/xgb/xproto"
)

const (
	maxX11StackWindows  = 1024
	maxX11ClientSearch  = 64
	x11ScopedCaptureTTL = 1500 * time.Millisecond
)

// errX11StackChanged is transient: callers polling for a settled state retry it.
var errX11StackChanged = fmt.Errorf("%w: window stack changed during scoped capture; observe again", ErrWindowChanging)

// x11StackItem is one viewable InputOutput child of the root window. Under a
// reparenting window manager the child is the frame and client is the
// managed application window found below it through WM_STATE.
type x11StackItem struct {
	top    xproto.Window
	client xproto.Window
	rect   image.Rectangle // root coordinates, including the border
	depth  byte
	visual xproto.Visualid
	window Window // identity of client; zero value when unidentified
}

// x11Stack lists visible top-level windows from top to bottom. The composite
// overlay window is excluded: it carries the compositor output rather than an
// application surface, and its identity would otherwise mask the screen.
func (x *xClient) x11Stack(ctx context.Context, overlay xproto.Window) ([]x11StackItem, error) {
	tree, err := xproto.QueryTree(x.conn, x.root).Reply()
	if err != nil || tree == nil {
		return nil, ErrUnavailable
	}
	if len(tree.Children) > maxX11StackWindows {
		return nil, errors.New("too many X11 windows for scoped capture")
	}
	children := tree.Children
	attrs := make([]xproto.GetWindowAttributesCookie, len(children))
	geoms := make([]xproto.GetGeometryCookie, len(children))
	for i, w := range children {
		attrs[i] = xproto.GetWindowAttributes(x.conn, w)
		geoms[i] = xproto.GetGeometry(x.conn, xproto.Drawable(w))
	}
	type visible struct {
		window xproto.Window
		rect   image.Rectangle
		depth  byte
		visual xproto.Visualid
	}
	shown := make([]visible, 0, 32)
	for i := len(children) - 1; i >= 0; i-- {
		attr, attrErr := attrs[i].Reply()
		geom, geomErr := geoms[i].Reply()
		if attrErr != nil || geomErr != nil || attr == nil || geom == nil {
			// A window destroyed after QueryTree no longer has pixels. The
			// before/after stack comparison reports the change.
			continue
		}
		if children[i] == overlay || attr.MapState != xproto.MapStateViewable || attr.Class != xproto.WindowClassInputOutput {
			continue
		}
		border := 2 * int(geom.BorderWidth)
		rect := image.Rect(int(geom.X), int(geom.Y), int(geom.X)+int(geom.Width)+border, int(geom.Y)+int(geom.Height)+border)
		shown = append(shown, visible{children[i], rect, geom.Depth, attr.Visual})
	}
	items := make([]x11StackItem, 0, len(shown))
	for _, v := range shown {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		client := x.x11ClientWindow(v.window)
		item := x11StackItem{top: v.window, client: client, rect: v.rect, depth: v.depth, visual: v.visual}
		if w, err := x.describeWindow(client); err == nil {
			item.window = w
		}
		items = append(items, item)
	}
	return items, nil
}

// x11ClientWindow follows ICCCM: the managed client is the first window at or
// below a top-level window that carries WM_STATE. Override-redirect windows
// and unmanaged sessions have no WM_STATE and identify themselves.
func (x *xClient) x11ClientWindow(top xproto.Window) xproto.Window {
	state, err := x.atom("WM_STATE", true)
	if err != nil || state == 0 {
		return top
	}
	queue := []xproto.Window{top}
	for visited := 0; len(queue) > 0 && visited < maxX11ClientSearch; visited++ {
		w := queue[0]
		queue = queue[1:]
		reply, err := xproto.GetProperty(x.conn, false, w, state, xproto.AtomAny, 0, 0).Reply()
		if err == nil && reply != nil && reply.Type != xproto.AtomNone {
			return w
		}
		tree, err := xproto.QueryTree(x.conn, w).Reply()
		if err != nil || tree == nil {
			continue
		}
		queue = append(queue, tree.Children...)
	}
	return top
}

func sameX11Stack(a, b []x11StackItem) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].top != b[i].top || a[i].client != b[i].client || a[i].rect != b[i].rect || a[i].window.Bounds != b[i].window.Bounds ||
			a[i].window.ScopeID != b[i].window.ScopeID || a[i].window.PID != b[i].window.PID ||
			a[i].window.Controllable != b[i].window.Controllable {
			return false
		}
	}
	return true
}

// x11Compositing reports whether a compositing manager owns _NET_WM_CM_Sn
// and, when it does, the composite overlay window. Without a compositing
// manager the overlay is not requested, because requesting it maps it.
func (x *xClient) x11Compositing() (bool, xproto.Window, error) {
	screen := 0
	for i, root := range x.setup.Roots {
		if root.Root == x.root {
			screen = i
		}
	}
	selection, err := x.atom(fmt.Sprintf("_NET_WM_CM_S%d", screen), true)
	if err != nil {
		return false, 0, err
	}
	if selection == 0 {
		return false, 0, nil
	}
	owner, err := xproto.GetSelectionOwner(x.conn, selection).Reply()
	if err != nil || owner == nil {
		return false, 0, ErrUnavailable
	}
	if owner.Owner == 0 {
		return false, 0, nil
	}
	if err := composite.Init(x.conn); err != nil {
		return true, 0, fmt.Errorf("%w: compositing manager without the Composite extension", ErrUnavailable)
	}
	version, err := composite.QueryVersion(x.conn, 0, 4).Reply()
	if err != nil || version == nil || (version.MajorVersion == 0 && version.MinorVersion < 3) {
		return true, 0, fmt.Errorf("%w: Composite 0.3 is required for isolated window capture", ErrUnavailable)
	}
	reply, err := composite.GetOverlayWindow(x.conn, x.root).Reply()
	composite.ReleaseOverlayWindow(x.conn, x.root)
	if err != nil || reply == nil {
		return true, 0, ErrUnavailable
	}
	return true, reply.OverlayWin, nil
}

// CaptureScoped returns only approved windows. Under a compositing manager
// each approved window is read from its own redirected pixmap, so translucent
// frames, client-side shadows and rounded corners cannot reveal windows
// below. Without a compositor the visible screen is exact and is cropped to
// approved layers. Every other visible window is replaced by an opaque mask.
func (x11) CaptureScoped(ctx context.Context, region image.Rectangle, allow func(Window) bool) (image.Image, error) {
	if waylandSession() {
		return nil, fmt.Errorf("%w: Wayland scoped capture is not qualified; use portal-authorized full display only", ErrUnavailable)
	}
	ctx, cancel := context.WithTimeout(ctx, x11ScopedCaptureTTL)
	defer cancel()
	x, err := openX(ctx)
	if err != nil {
		return nil, err
	}
	defer x.close()
	root, err := x.geometry(xproto.Drawable(x.root))
	if err != nil {
		return nil, err
	}
	if region.Empty() || !region.In(root) || int64(region.Dx())*int64(region.Dy()) > MaxCapturePixels {
		return nil, errors.New("capture region is outside supported desktop bounds")
	}
	compositing, overlay, err := x.x11Compositing()
	if err != nil {
		return nil, err
	}
	before, err := x.x11Stack(ctx, overlay)
	if err != nil {
		return nil, err
	}
	var screen *image.RGBA
	layers := make([]scopeLayer, 0, len(before)+1)
	var rendered []Window
	var covers []image.Rectangle
	total := int64(region.Dx()) * int64(region.Dy())
	showShell := shellSurfacesVisible(ctx)
	shellTypes := x.x11ShellTypeAtoms()
	layerPixels := func(item x11StackItem, visible image.Rectangle) (*image.RGBA, error) {
		var img *image.RGBA
		var err error
		if compositing {
			img, err = x.x11WindowPixmap(ctx, item, visible)
		}
		if !compositing || errors.Is(err, errX11NotRedirected) {
			// An unredirected window (no compositor, or a fullscreen
			// window the compositor unredirected) is painted directly
			// and cannot be translucent.
			if screen == nil {
				screen, err = x.x11RootImage(ctx, region)
			}
			if err == nil {
				img = screen.SubImage(visible).(*image.RGBA)
			}
		}
		return img, err
	}
	for _, item := range before {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		visible := item.rect.Intersect(region)
		if scopeLayerHidden(item.rect, region, covers) {
			continue
		}
		covers = append(covers, visible)
		// Only the visible part participates in composition, so the layer
		// rectangle is clipped before any pixels are requested.
		layer := scopeLayer{rect: visible}
		w := item.window
		pixels := int64(visible.Dx()) * int64(visible.Dy())
		approved := w.Controllable && w.ScopeID != "" && allow(w)
		// Panels/docks and desktop windows are shell surfaces, never scope
		// pixels, whichever process draws them.
		shell := (approved || showShell) && x.x11DockOrDesktop(item, shellTypes)
		if approved && !shell && pixels <= int64(MaxCapturePixels)-total {
			total += pixels
			rendered = append(rendered, w)
			img, err := layerPixels(item, visible)
			if err != nil {
				return nil, err
			}
			layer.pixels = img
		} else if showShell && shell && pixels <= int64(MaxCapturePixels)-total && x11ShellSurface(true, w) {
			// Owner-enabled panel/dock or desktop window. It stays
			// uncontrollable; a render failure keeps it masked.
			total += pixels
			if img, err := layerPixels(item, visible); err == nil {
				layer.pixels = img
			}
		}
		layers = append(layers, layer)
	}
	if showShell {
		// The bottom layer is the desktop background: only parts of the
		// region that no top-level window covers show through it. Under a
		// compositing manager that is the shell's own drawing (wallpaper,
		// panels painted on the stage).
		if screen == nil {
			screen, err = x.x11RootImage(ctx, region)
		}
		if err == nil {
			layers = append(layers, scopeLayer{rect: region, pixels: screen})
		}
	}
	after, err := x.x11Stack(ctx, overlay)
	if err != nil {
		return nil, err
	}
	if !sameX11Stack(before, after) {
		return nil, errX11StackChanged
	}
	for _, w := range rendered {
		if !allow(w) {
			return nil, ErrScopeDenied
		}
	}
	recordCapture(ctx, region, layers)
	return compositeScoped(region, layers), ctx.Err()
}

var errX11NotRedirected = errors.New("X11 window is not redirected")

func (x *xClient) x11WindowPixmap(ctx context.Context, item x11StackItem, visible image.Rectangle) (*image.RGBA, error) {
	pixmap, err := xproto.NewPixmapId(x.conn)
	if err != nil {
		return nil, err
	}
	if err := composite.NameWindowPixmapChecked(x.conn, item.top, pixmap).Check(); err != nil {
		return nil, errX11NotRedirected
	}
	defer xproto.FreePixmap(x.conn, pixmap)
	local := visible.Sub(item.rect.Min)
	reply, _, err := x.x11Image(ctx, xproto.Drawable(pixmap), local)
	if err != nil {
		return nil, errors.New("isolated X11 window pixels are unavailable")
	}
	visual := reply.visual
	if visual == 0 {
		visual = item.visual
	}
	img, err := x.decodeX11Reply(ctx, visible, reply.depth, visual, reply.data)
	if err != nil || item.client == item.top {
		return img, err
	}
	// A compositing manager may redirect the managed client separately from
	// its frame (Mutter with mutter-x11-frames does). The frame pixmap then
	// holds stale client pixels, so the client's own pixmap is drawn over it.
	return img, x.overlayX11Client(ctx, item, img)
}

func (x *xClient) overlayX11Client(ctx context.Context, item x11StackItem, img *image.RGBA) error {
	attr, err := xproto.GetWindowAttributes(x.conn, item.client).Reply()
	if err != nil || attr == nil {
		return errors.New("isolated X11 client attributes are unavailable")
	}
	geom, err := xproto.GetGeometry(x.conn, xproto.Drawable(item.client)).Reply()
	if err != nil || geom == nil {
		return errors.New("isolated X11 client geometry is unavailable")
	}
	at, err := xproto.TranslateCoordinates(x.conn, item.client, x.root, 0, 0).Reply()
	if err != nil || at == nil {
		return errors.New("isolated X11 client position is unavailable")
	}
	// The window pixmap starts at the outer border corner.
	border := int(geom.BorderWidth)
	origin := image.Pt(int(at.DstX)-border, int(at.DstY)-border)
	full := image.Rectangle{Min: origin, Max: origin.Add(image.Pt(int(geom.Width)+2*border, int(geom.Height)+2*border))}
	part := full.Intersect(img.Bounds())
	if part.Empty() {
		return nil
	}
	pixmap, err := xproto.NewPixmapId(x.conn)
	if err != nil {
		return err
	}
	if err := composite.NameWindowPixmapChecked(x.conn, item.client, pixmap).Check(); err != nil {
		return nil // not redirected: its pixels are already in the frame pixmap
	}
	defer xproto.FreePixmap(x.conn, pixmap)
	local := part.Sub(origin)
	reply, _, err := x.x11Image(ctx, xproto.Drawable(pixmap), local)
	if err != nil {
		return errors.New("isolated X11 client pixels are unavailable")
	}
	client, err := x.decodeX11Reply(ctx, part, reply.depth, attr.Visual, reply.data)
	if err != nil {
		return err
	}
	draw.Draw(img, part, client, part.Min, draw.Src)
	return nil
}

func (x *xClient) x11RootImage(ctx context.Context, region image.Rectangle) (*image.RGBA, error) {
	reply, _, err := x.x11Image(ctx, xproto.Drawable(x.root), region)
	if err != nil {
		return nil, errors.New("X11 screen pixels are unavailable")
	}
	return x.decodeX11Reply(ctx, region, reply.depth, reply.visual, reply.data)
}

func (x *xClient) decodeX11Reply(ctx context.Context, rect image.Rectangle, depth byte, visualID xproto.Visualid, data []byte) (*image.RGBA, error) {
	var format xproto.Format
	found := false
	for _, candidate := range x.setup.PixmapFormats {
		if candidate.Depth == depth {
			format, found = candidate, true
			break
		}
	}
	if !found {
		return nil, errors.New("unsupported X11 pixmap depth")
	}
	for _, root := range x.setup.Roots {
		for _, d := range root.AllowedDepths {
			for _, visual := range d.Visuals {
				if visual.VisualId == visualID {
					return decodeXImageFull(ctx, rect, format, visual, x.setup.ImageByteOrder, data)
				}
			}
		}
	}
	return nil, errors.New("unsupported X11 capture visual")
}

// decodeXImageFull decodes at native resolution into an RGBA image whose
// bounds equal rect. ARGB visuals are premultiplied, so dropping alpha is an
// exact composition over the opaque black mask.
func decodeXImageFull(ctx context.Context, rect image.Rectangle, format xproto.Format, visual xproto.VisualInfo, order byte, data []byte) (*image.RGBA, error) {
	bpp, pad := int(format.BitsPerPixel), int(format.ScanlinePad)
	if visual.Class != xproto.VisualClassTrueColor || (bpp != 16 && bpp != 24 && bpp != 32) || (pad != 8 && pad != 16 && pad != 32) {
		return nil, errors.New("unsupported X11 pixel format")
	}
	w, h := rect.Dx(), rect.Dy()
	stride := ((w*bpp + pad - 1) / pad) * pad / 8
	if w <= 0 || h <= 0 || len(data) < stride*h {
		return nil, errors.New("incomplete X11 image")
	}
	out := image.NewRGBA(rect)
	red, green, blue := xChannel(visual.RedMask), xChannel(visual.GreenMask), xChannel(visual.BlueMask)
	n := bpp / 8
	for row := range h {
		if row&63 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		src := row * stride
		dst := row * out.Stride
		for col := range w {
			i := src + col*n
			var pixel uint32
			if order == xproto.ImageOrderLSBFirst {
				for j := n - 1; j >= 0; j-- {
					pixel = pixel<<8 | uint32(data[i+j])
				}
			} else {
				for j := range n {
					pixel = pixel<<8 | uint32(data[i+j])
				}
			}
			p := dst + col*4
			out.Pix[p], out.Pix[p+1], out.Pix[p+2], out.Pix[p+3] = red(pixel), green(pixel), blue(pixel), 255
		}
	}
	return out, nil
}
