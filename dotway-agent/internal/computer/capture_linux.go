//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math/bits"

	"github.com/jezek/xgb/randr"
	"github.com/jezek/xgb/xproto"
)

func (x11) Capture(ctx context.Context, region *image.Rectangle) (image.Image, error) {
	return (x11{}).capture(ctx, region, false)
}

func (x11) CaptureNative(ctx context.Context, region *image.Rectangle) (image.Image, error) {
	return (x11{}).capture(ctx, region, true)
}

func (x11) capture(ctx context.Context, region *image.Rectangle, native bool) (image.Image, error) {
	if protected, reason, known := linuxSessionProtection(ctx); known && protected {
		if reason == "" {
			reason = "Linux graphical session is locked or inactive"
		}
		return nil, fmt.Errorf("%w: %w: %s", ErrUnavailable, ErrProtectedSurface, reason)
	}
	if waylandSession() {
		if region != nil {
			return nil, fmt.Errorf("%w: Wayland portal region capture is not qualified; use the authorized full-display target only", ErrUnavailable)
		}
		// The consent portal route of Spec009 stays as it was. Only the native
		// frames of the new display runtime wait for a qualified cohort.
		if native && !waylandCaptureQualified {
			return nil, fmt.Errorf("%w: Wayland ScreenCast/PipeWire capture is implemented but not native-qualified on this cohort", ErrUnavailable)
		}
		return captureWaylandScreenCast(ctx)
	}
	x, err := openX(ctx)
	if err != nil {
		return nil, err
	}
	defer x.close()
	root, err := x.geometry(xproto.Drawable(x.root))
	if err != nil {
		return nil, err
	}
	rect := root
	if region != nil {
		rect = *region
	}
	w, h := rect.Dx(), rect.Dy()
	if rect.Empty() || !rect.In(root) || rect.Min.X > 32767 || rect.Min.Y > 32767 || int64(w)*int64(h) > MaxCapturePixels {
		return nil, errors.New("capture region is outside supported desktop bounds")
	}
	reply, _, err := x.x11Image(ctx, xproto.Drawable(x.root), rect)
	if err != nil {
		return nil, err
	}
	var format xproto.Format
	for _, candidate := range x.setup.PixmapFormats {
		if candidate.Depth == reply.depth {
			format = candidate
			break
		}
	}
	for _, root := range x.setup.Roots {
		for _, depth := range root.AllowedDepths {
			for _, visual := range depth.Visuals {
				if visual.VisualId == reply.visual {
					return decodeXImage(ctx, rect, format, visual, x.setup.ImageByteOrder, reply.data, native)
				}
			}
		}
	}
	return nil, errors.New("unsupported X11 capture visual")
}

func decodeXImage(ctx context.Context, rect image.Rectangle, format xproto.Format, visual xproto.VisualInfo, order byte, data []byte, native bool) (image.Image, error) {
	bpp, pad := int(format.BitsPerPixel), int(format.ScanlinePad)
	if visual.Class != xproto.VisualClassTrueColor || (bpp != 16 && bpp != 24 && bpp != 32) || (pad != 8 && pad != 16 && pad != 32) {
		return nil, errors.New("unsupported X11 pixel format")
	}
	w, h := rect.Dx(), rect.Dy()
	stride := ((w*bpp + pad - 1) / pad) * pad / 8
	if len(data) < stride*h {
		return nil, errors.New("incomplete X11 screenshot")
	}
	outW, outH := w, h
	if !native {
		outW, outH = CaptureSize(rect)
	}
	out := image.NewRGBA(image.Rect(0, 0, outW, outH))
	red, green, blue := xChannel(visual.RedMask), xChannel(visual.GreenMask), xChannel(visual.BlueMask)
	n := bpp / 8
	if n == 4 && order == xproto.ImageOrderLSBFirst && outW == w && outH == h &&
		visual.RedMask == 0xff0000 && visual.GreenMask == 0xff00 && visual.BlueMask == 0xff {
		// Nearly every X server uses this layout. The generic path below
		// gives the same bytes, about ten times slower.
		for row := range h {
			if row%64 == 0 && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			copyBGRAOpaque(out.Pix[row*out.Stride:(row+1)*out.Stride], data[row*stride:row*stride+w*4])
		}
		return out, nil
	}
	for row := range outH {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		src := (row * h / outH) * stride
		for col := range outW {
			i := src + (col*w/outW)*n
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
			p := row*out.Stride + col*4
			out.Pix[p], out.Pix[p+1], out.Pix[p+2], out.Pix[p+3] = red(pixel), green(pixel), blue(pixel), 255
		}
	}
	return out, nil
}

func xChannel(mask uint32) func(uint32) byte {
	shift := bits.TrailingZeros32(mask)
	if mask == 0 {
		return func(uint32) byte { return 0 }
	}
	maximum := uint64(mask >> shift)
	return func(value uint32) byte {
		return byte((uint64((value&mask)>>shift)*255 + maximum/2) / maximum)
	}
}

func (x11) Displays(ctx context.Context) ([]Display, error) {
	x, err := openX(ctx)
	if err != nil {
		return nil, err
	}
	defer x.close()
	if randr.Init(x.conn) == nil {
		version, err := randr.QueryVersion(x.conn, 1, 5).Reply()
		if err == nil && (version.MajorVersion > 1 || version.MajorVersion == 1 && version.MinorVersion >= 5) {
			monitors, err := randr.GetMonitors(x.conn, x.root, true).Reply()
			if err != nil {
				return nil, err
			}
			if len(monitors.Monitors) > 0 {
				displays := make([]Display, 0, len(monitors.Monitors))
				for _, m := range monitors.Monitors {
					name, err := xproto.GetAtomName(x.conn, m.Name).Reply()
					if err != nil {
						return nil, err
					}
					min := image.Pt(int(m.X), int(m.Y))
					rect := image.Rectangle{Min: min, Max: min.Add(image.Pt(int(m.Width), int(m.Height)))}
					displays = append(displays, Display{ID: name.Name, Primary: m.Primary, Bounds: BoundsOf(rect)})
				}
				return displays, nil
			}
		}
	}
	bounds, err := x.geometry(xproto.Drawable(x.root))
	if err != nil {
		return nil, err
	}
	return []Display{{ID: "x11-root", Primary: true, Bounds: BoundsOf(bounds)}}, nil
}
