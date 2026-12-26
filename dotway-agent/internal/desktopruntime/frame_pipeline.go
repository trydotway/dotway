package desktopruntime

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"
	"math"
	"time"
)

type PixelFormat string

const (
	PixelRGBA8 PixelFormat = "rgba8"
	PixelBGRA8 PixelFormat = "bgra8"
)

type ColorSpace string

const (
	ColorSRGB  ColorSpace = "srgb"
	ColorHDR10 ColorSpace = "hdr10"
	ColorSCRGB ColorSpace = "scrgb"
)

type NativeFrame struct {
	TargetID           string
	SessionGeneration  uint64
	TopologyGeneration uint64

	// Bounds is the normalized native-physical-pixel rectangle represented by
	// the frame after Rotation is applied. It may have a negative origin.
	Bounds Rect

	Width       int
	Height      int
	Stride      int
	Pixels      []byte
	Format      PixelFormat
	ColorSpace  ColorSpace
	Rotation    int
	CapturedAt  time.Time
	Initialized bool
	Protected   bool

	// Backend is the native route that produced the pixels. FallbackReason is
	// set when the preferred route was not used for this frame.
	Backend        string
	FallbackReason string
}

type ProcessedFrame struct {
	Source          Rect
	Width           int
	Height          int
	Format          string
	Stride          int
	Bytes           []byte
	TransformScaleX float64
	TransformScaleY float64
}

func ValidateNativeFrame(f NativeFrame, maxPixels int, targetID string, sessionGen, topologyGen uint64, now time.Time, maxAge time.Duration) error {
	if f.Protected {
		return &Error{Category: "PROTECTED_CONTENT", Message: "native surface is protected"}
	}
	if !f.Initialized {
		return &Error{Category: "FRAME_INVALID", Message: "native frame is uninitialized"}
	}
	if f.TargetID == "" || f.TargetID != targetID || f.SessionGeneration != sessionGen || f.TopologyGeneration != topologyGen {
		return targetChanged("native frame target or generation changed")
	}
	if f.Width <= 0 || f.Height <= 0 || f.Bounds.empty() {
		return &Error{Category: "FRAME_INVALID", Message: "native frame dimensions are invalid"}
	}
	pixels := int64(f.Width) * int64(f.Height)
	if pixels <= 0 || pixels > int64(maxPixels) {
		return resourceLimit("native frame exceeds pixel limit")
	}
	if f.Stride < f.Width*4 || int64(f.Stride)*int64(f.Height) != int64(len(f.Pixels)) {
		return &Error{Category: "FRAME_INVALID", Message: "native frame stride or payload length is invalid"}
	}
	switch f.Format {
	case PixelRGBA8, PixelBGRA8:
	default:
		return &Error{Category: "FRAME_INVALID", Message: "unsupported native pixel format"}
	}
	switch f.ColorSpace {
	case "", ColorSRGB:
	case ColorHDR10, ColorSCRGB:
		return &Error{Category: "UNSUPPORTED_TARGET", Message: "HDR source requires a qualified SDR conversion"}
	default:
		return &Error{Category: "UNSUPPORTED_TARGET", Message: "unqualified source color space"}
	}
	if f.CapturedAt.IsZero() {
		return &Error{Category: "FRAME_INVALID", Message: "native frame has no capture timestamp"}
	}
	if f.CapturedAt.After(now.Add(time.Second)) {
		return &Error{Category: "FRAME_INVALID", Message: "native frame timestamp is in the future"}
	}
	if maxAge > 0 && now.Sub(f.CapturedAt) > maxAge {
		return &Error{Category: "FRAME_NOT_FRESH", Message: "native frame is stale", Retryable: true}
	}
	wantW, wantH := f.Width, f.Height
	switch f.Rotation {
	case 0, 180:
	case 90, 270:
		wantW, wantH = f.Height, f.Width
	default:
		return &Error{Category: "FRAME_INVALID", Message: "unsupported rotation"}
	}
	if f.Bounds.Width != wantW || f.Bounds.Height != wantH {
		return &Error{Category: "FRAME_INVALID", Message: "native bounds do not match rotated dimensions"}
	}
	return nil
}

// normalizeRegion converts region of a validated frame to canonical top-left
// RGBA with opaque alpha. region uses the coordinates of f.Bounds and must be
// inside it. The result is a new buffer: no pixels are shared between requests
// or with the native frame.
func normalizeRegion(f NativeFrame, region Rect) *image.RGBA {
	out := image.NewRGBA(image.Rect(0, 0, region.Width, region.Height))
	left, top := region.X-f.Bounds.X, region.Y-f.Bounds.Y
	for y := 0; y < region.Height; y++ {
		// Source position of the first pixel of this output row, and the step
		// to the pixel right of it, in the unrotated native surface.
		ox, oy := left, top+y
		var sx, sy, step int
		switch f.Rotation {
		case 0:
			sx, sy, step = ox, oy, 4
		case 90:
			sx, sy, step = oy, f.Height-1-ox, -f.Stride
		case 180:
			sx, sy, step = f.Width-1-ox, f.Height-1-oy, -4
		case 270:
			sx, sy, step = f.Width-1-oy, ox, f.Stride
		}
		at := sy*f.Stride + sx*4
		row := out.Pix[y*out.Stride:][:region.Width*4]
		if step == 4 {
			src := f.Pixels[at:][:len(row)]
			if f.Format == PixelBGRA8 {
				for i := 0; i+4 <= len(row) && i+4 <= len(src); i += 4 {
					binary.LittleEndian.PutUint32(row[i:], bgraToOpaqueRGBA(binary.LittleEndian.Uint32(src[i:])))
				}
				continue
			}
			for i := 0; i+4 <= len(row) && i+4 <= len(src); i += 4 {
				binary.LittleEndian.PutUint32(row[i:], binary.LittleEndian.Uint32(src[i:])|0xff000000)
			}
			continue
		}
		for i := 0; i < len(row); i += 4 {
			pixel := binary.LittleEndian.Uint32(f.Pixels[at:])
			if f.Format == PixelBGRA8 {
				pixel = bgraToOpaqueRGBA(pixel)
			}
			binary.LittleEndian.PutUint32(row[i:], pixel|0xff000000)
			at += step
		}
	}
	return out
}

func bgraToOpaqueRGBA(v uint32) uint32 {
	return v&0x0000ff00 | v>>16&0xff | v&0xff<<16 | 0xff000000
}

type areaTap struct {
	index  int
	weight float32
}

func areaTaps(src, dst int) [][]areaTap {
	taps := make([][]areaTap, dst)
	scale := float64(src) / float64(dst)
	for d := 0; d < dst; d++ {
		start, end := float64(d)*scale, float64(d+1)*scale
		for s := int(start); s < src && float64(s) < end; s++ {
			lo, hi := math.Max(start, float64(s)), math.Min(end, float64(s+1))
			if hi > lo {
				taps[d] = append(taps[d], areaTap{s, float32((hi - lo) / scale)})
			}
		}
	}
	return taps
}

// ResizeAreaForTest exposes the ported legacy area-resize algorithm only to
// packages inside the Agent module for differential tests. It never upscales.
func ResizeAreaForTest(src image.Image, dw, dh int) *image.RGBA {
	return resizeArea(src, dw, dh)
}

// resizeArea is ported from internal/tools/desktop_image.go so UDR preserves
// the current quality downscale behavior without importing the tool layer.
func resizeArea(src image.Image, dw, dh int) *image.RGBA {
	in := toRGBA(src)
	sw, sh := in.Rect.Dx(), in.Rect.Dy()
	if dw >= sw && dh >= sh {
		return in
	}
	xTaps, yTaps := areaTaps(sw, dw), areaTaps(sh, dh)
	horizontal := make([]float32, dw*3)
	accum := make([]float32, dw*3)
	out := image.NewRGBA(image.Rect(0, 0, dw, dh))
	lastRow := -1
	for y, taps := range yTaps {
		clear(accum)
		for _, t := range taps {
			if t.index != lastRow {
				row := in.Pix[t.index*in.Stride:]
				for x, xtaps := range xTaps {
					var r, g, b float32
					for _, xtap := range xtaps {
						p := row[xtap.index*4:]
						r += float32(p[0]) * xtap.weight
						g += float32(p[1]) * xtap.weight
						b += float32(p[2]) * xtap.weight
					}
					horizontal[x*3], horizontal[x*3+1], horizontal[x*3+2] = r, g, b
				}
				lastRow = t.index
			}
			for i, sample := range horizontal {
				accum[i] += sample * t.weight
			}
		}
		for x := 0; x < dw; x++ {
			i := y*out.Stride + x*4
			out.Pix[i], out.Pix[i+1], out.Pix[i+2], out.Pix[i+3] =
				clampByte(accum[x*3]), clampByte(accum[x*3+1]), clampByte(accum[x*3+2]), 255
		}
	}
	return out
}

func toRGBA(src image.Image) *image.RGBA {
	if rgba, ok := src.(*image.RGBA); ok && rgba.Rect.Min == (image.Point{}) {
		return rgba
	}
	b := src.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(out, out.Rect, src, b.Min, draw.Src)
	return out
}

func clampByte(v float32) uint8 {
	switch {
	case v <= 0:
		return 0
	case v >= 255:
		return 255
	default:
		return uint8(v + 0.5)
	}
}

// encodeCanonical returns the encoded image. For raw output the result is the
// pixel buffer of img itself, which the caller hands over.
func encodeCanonical(img *image.RGBA, format string, quality int) ([]byte, int, error) {
	switch format {
	case "raw_rgba8":
		return img.Pix, img.Stride, nil
	case "png":
		var b bytes.Buffer
		if err := png.Encode(&b, img); err != nil {
			return nil, 0, err
		}
		return b.Bytes(), 0, nil
	case "jpeg":
		var b bytes.Buffer
		if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: quality}); err != nil {
			return nil, 0, err
		}
		return b.Bytes(), 0, nil
	default:
		return nil, 0, invalid("unsupported image format")
	}
}

func ProcessNativeFrame(f NativeFrame, expectedTargetID string, expectedSessionGen, expectedTopologyGen uint64, region *Rect, out Output, maxPixels int, now time.Time, maxAge time.Duration) (ProcessedFrame, error) {
	if err := ValidateNativeFrame(f, maxPixels, expectedTargetID, expectedSessionGen, expectedTopologyGen, now, maxAge); err != nil {
		return ProcessedFrame{}, err
	}
	source := f.Bounds
	if region != nil {
		source = *region
		if !f.Bounds.contains(source) {
			return ProcessedFrame{}, invalid("region must be fully contained by target bounds")
		}
		if int64(source.Width)*int64(source.Height) > int64(maxPixels) {
			return ProcessedFrame{}, resourceLimit("crop exceeds pixel limit")
		}
	}
	format, quality, ow, oh, err := validateOutput(out, source.Width, source.Height)
	if err != nil {
		return ProcessedFrame{}, err
	}
	normalized := normalizeRegion(f, source)
	if ow != source.Width || oh != source.Height {
		resized := resizeArea(normalized, ow, oh)
		clear(normalized.Pix)
		normalized = resized
	}
	payload, stride, err := encodeCanonical(normalized, format, quality)
	if format != "raw_rgba8" {
		clear(normalized.Pix)
	}
	if err != nil {
		return ProcessedFrame{}, err
	}
	return ProcessedFrame{
		Source: source, Width: ow, Height: oh, Format: format, Stride: stride, Bytes: payload,
		TransformScaleX: float64(source.Width) / float64(ow),
		TransformScaleY: float64(source.Height) / float64(oh),
	}, nil
}

func MapImagePoint(source Rect, outputWidth, outputHeight, x, y int) (int, int, bool) {
	if source.empty() || outputWidth <= 0 || outputHeight <= 0 || x < 0 || y < 0 || x >= outputWidth || y >= outputHeight {
		return 0, 0, false
	}
	sx := min(source.Width-1, int(math.Round(float64(x)*float64(source.Width)/float64(outputWidth))))
	sy := min(source.Height-1, int(math.Round(float64(y)*float64(source.Height)/float64(outputHeight))))
	return source.X + sx, source.Y + sy, true
}
