package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"
	"math"
	"time"

	webp "github.com/mayahiro/go-webp"
)

// coordinateSpace maps image pixels of one frame to screen pixels.
type coordinateSpace struct {
	OriginX, OriginY          int
	ScaleX, ScaleY            float64
	ImageWidth, ImageHeight   int
	ScreenWidth, ScreenHeight int
	StateEpoch                uint64
}

func newCoordinateSpace(rect image.Rectangle, imageWidth, imageHeight int, epoch uint64) *coordinateSpace {
	if imageWidth <= 0 || imageHeight <= 0 || rect.Empty() {
		return nil
	}
	return &coordinateSpace{
		OriginX: rect.Min.X, OriginY: rect.Min.Y,
		ScaleX: float64(rect.Dx()) / float64(imageWidth), ScaleY: float64(rect.Dy()) / float64(imageHeight),
		ImageWidth: imageWidth, ImageHeight: imageHeight,
		ScreenWidth: rect.Dx(), ScreenHeight: rect.Dy(), StateEpoch: epoch,
	}
}

func (c *coordinateSpace) toScreen(p image.Point) (image.Point, bool) {
	if p.X < 0 || p.Y < 0 || p.X >= c.ImageWidth || p.Y >= c.ImageHeight {
		return image.Point{}, false
	}
	x := min(c.ScreenWidth-1, int(math.Round(float64(p.X)*c.ScaleX)))
	y := min(c.ScreenHeight-1, int(math.Round(float64(p.Y)*c.ScaleY)))
	return image.Pt(c.OriginX+x, c.OriginY+y), true
}

func (c *coordinateSpace) toMap() map[string]any {
	return map[string]any{
		"origin_x": c.OriginX, "origin_y": c.OriginY,
		"scale_x": math.Round(c.ScaleX*1e6) / 1e6, "scale_y": math.Round(c.ScaleY*1e6) / 1e6,
		"image_width": c.ImageWidth, "image_height": c.ImageHeight,
		"screen_width": c.ScreenWidth, "screen_height": c.ScreenHeight,
		"state_epoch": c.StateEpoch,
	}
}

// targetSize keeps the aspect ratio and limits the longest edge; it never upscales.
func targetSize(w, h, maxEdge int) (int, int) {
	if maxEdge <= 0 || (w <= maxEdge && h <= maxEdge) {
		return w, h
	}
	if w >= h {
		return maxEdge, max(1, int(math.Round(float64(h)*float64(maxEdge)/float64(w))))
	}
	return max(1, int(math.Round(float64(w)*float64(maxEdge)/float64(h)))), maxEdge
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

type areaTap struct {
	index  int
	weight float32
}

// areaTaps returns, for each destination sample, the source samples it covers
// and their coverage weights (summing to 1).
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

// resizeArea downscales with exact area averaging, which keeps thin text strokes
// legible instead of dropping or ANDing pixels.
func resizeArea(src image.Image, dw, dh int) *image.RGBA {
	in := toRGBA(src)
	sw, sh := in.Rect.Dx(), in.Rect.Dy()
	if dw >= sw && dh >= sh {
		return in
	}
	if dw > 0 && dh > 0 && sw%dw == 0 && sh%dh == 0 {
		return resizeAreaInteger(in, dw, dh, sw/dw, sh/dh)
	}
	return resizeAreaGeneric(in, dw, dh)
}

// resizeAreaInteger is the exact box-filter fast path for integer scale ratios
// such as the W12 2560x1440 -> 1280x720 profile. It is mathematically the
// same area average as resizeAreaGeneric but avoids per-destination tap slices
// and float accumulation.
func resizeAreaInteger(in *image.RGBA, dw, dh, scaleX, scaleY int) *image.RGBA {
	if scaleX == 2 && scaleY == 2 {
		return resizeArea2x(in, dw, dh)
	}
	out := image.NewRGBA(image.Rect(0, 0, dw, dh))
	denom := uint32(scaleX * scaleY)
	round := denom / 2
	for y := 0; y < dh; y++ {
		sy0 := y * scaleY
		for x := 0; x < dw; x++ {
			sx0 := x * scaleX
			var r, g, b uint32
			for sy := 0; sy < scaleY; sy++ {
				row := in.Pix[(sy0+sy)*in.Stride:]
				for sx := 0; sx < scaleX; sx++ {
					p := row[(sx0+sx)*4:]
					r += uint32(p[0])
					g += uint32(p[1])
					b += uint32(p[2])
				}
			}
			i := y*out.Stride + x*4
			out.Pix[i] = uint8((r + round) / denom)
			out.Pix[i+1] = uint8((g + round) / denom)
			out.Pix[i+2] = uint8((b + round) / denom)
			out.Pix[i+3] = 255
		}
	}
	return out
}

func resizeArea2x(in *image.RGBA, dw, dh int) *image.RGBA {
	out := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		row0 := in.Pix[(y*2)*in.Stride:]
		row1 := in.Pix[(y*2+1)*in.Stride:]
		dst := out.Pix[y*out.Stride:]
		for x := 0; x < dw; x++ {
			s := x * 8
			d := x * 4
			dst[d] = uint8((uint32(row0[s]) + uint32(row0[s+4]) + uint32(row1[s]) + uint32(row1[s+4]) + 2) / 4)
			dst[d+1] = uint8((uint32(row0[s+1]) + uint32(row0[s+5]) + uint32(row1[s+1]) + uint32(row1[s+5]) + 2) / 4)
			dst[d+2] = uint8((uint32(row0[s+2]) + uint32(row0[s+6]) + uint32(row1[s+2]) + uint32(row1[s+6]) + 2) / 4)
			dst[d+3] = 255
		}
	}
	return out
}

func resizeAreaGeneric(in *image.RGBA, dw, dh int) *image.RGBA {
	sw, sh := in.Rect.Dx(), in.Rect.Dy()
	xTaps, yTaps := areaTaps(sw, dw), areaTaps(sh, dh)
	// A destination row only needs the source rows covered by its taps.
	// Keep the most recent horizontal row for neighboring fractional taps.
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
		for x := range dw {
			i := y*out.Stride + x*4
			out.Pix[i], out.Pix[i+1], out.Pix[i+2], out.Pix[i+3] =
				clampByte(accum[x*3]), clampByte(accum[x*3+1]), clampByte(accum[x*3+2]), 255
		}
	}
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

func fingerprintDesktopImage(img image.Image) string {
	rgba := toRGBA(img)
	h := sha256.New()
	var dims [8]byte
	binary.LittleEndian.PutUint32(dims[:4], uint32(rgba.Rect.Dx()))
	binary.LittleEndian.PutUint32(dims[4:], uint32(rgba.Rect.Dy()))
	_, _ = h.Write(dims[:])
	_, _ = h.Write(rgba.Pix)
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:8])
}

type desktopAutoPolicy struct {
	Deadline    time.Duration
	TargetBytes int
	Readability string
}

func desktopAbsInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

type desktopContentStats struct {
	FlatRatio    float64
	TextureScore float64
	ColorScore   float64
}

type desktopCodecSelection struct {
	Requested   string
	Format      string
	Quality     int
	Reason      string
	DeadlineMS  int
	TargetBytes int
	Readability string
}

func (s *desktopCodecSelection) profileKey() string {
	if s == nil {
		return ""
	}
	return s.Requested + "|" + s.Format + "|" + fmt.Sprint(s.Quality) + "|" + fmt.Sprint(s.DeadlineMS) + "|" + fmt.Sprint(s.TargetBytes) + "|" + s.Readability
}

func (s *desktopCodecSelection) toMap() map[string]any {
	if s == nil || s.Requested != "auto" {
		return nil
	}
	return map[string]any{
		"requested_format": s.Requested,
		"selected_format":  s.Format,
		"selected_quality": s.Quality,
		"reason":           s.Reason,
		"deadline_ms":      s.DeadlineMS,
		"target_bytes":     s.TargetBytes,
		"readability":      s.Readability,
	}
}

func analyzeDesktopContent(img image.Image) desktopContentStats {
	rgba := toRGBA(img)
	b := rgba.Bounds()
	const step = 8
	var flat, pairs int
	var texture, colorTotal float64
	lumaAt := func(x, y int) int {
		i := y*rgba.Stride + x*4
		return (299*int(rgba.Pix[i]) + 587*int(rgba.Pix[i+1]) + 114*int(rgba.Pix[i+2])) / 1000
	}
	for y := b.Min.Y; y+step < b.Max.Y; y += step {
		for x := b.Min.X; x+step < b.Max.X; x += step {
			l := lumaAt(x, y)
			right := desktopAbsInt(l - lumaAt(x+step, y))
			down := desktopAbsInt(l - lumaAt(x, y+step))
			texture += float64(right + down)
			if right <= 4 {
				flat++
			}
			if down <= 4 {
				flat++
			}
			pairs += 2

			i := y*rgba.Stride + x*4
			r, g, bv := int(rgba.Pix[i]), int(rgba.Pix[i+1]), int(rgba.Pix[i+2])
			mx := max(r, max(g, bv))
			mn := min(r, min(g, bv))
			colorTotal += float64(mx - mn)
		}
	}
	if pairs == 0 {
		return desktopContentStats{}
	}
	return desktopContentStats{
		FlatRatio:    float64(flat) / float64(pairs),
		TextureScore: texture / float64(pairs),
		ColorScore:   colorTotal / (float64(pairs) / 2),
	}
}

func parseDesktopAutoPolicy(args map[string]any, format string) (desktopAutoPolicy, error) {
	policy := desktopAutoPolicy{Readability: "balanced"}
	hasAutoHint := false
	for _, key := range []string{"deadline_ms", "target_bytes", "readability"} {
		if _, ok := args[key]; ok {
			hasAutoHint = true
			break
		}
	}
	if format != "auto" {
		if hasAutoHint {
			return policy, errors.New("deadline_ms, target_bytes and readability are only valid with format auto")
		}
		return policy, nil
	}
	if _, ok := args["deadline_ms"]; ok {
		ms, err := desktopInteger(args, "deadline_ms")
		if err != nil || ms < 1 || ms > 5000 {
			return policy, errors.New("deadline_ms must be an integer from 1 to 5000")
		}
		policy.Deadline = time.Duration(ms) * time.Millisecond
	}
	if _, ok := args["target_bytes"]; ok {
		n, err := desktopInteger(args, "target_bytes")
		if err != nil || n < 1024 || n > 16*1024*1024 {
			return policy, errors.New("target_bytes must be an integer from 1024 to 16777216")
		}
		policy.TargetBytes = n
	}
	if raw, ok := args["readability"]; ok {
		value, ok := raw.(string)
		if !ok {
			return policy, errors.New("readability must be a string")
		}
		switch value {
		case "balanced", "text", "lossless":
			policy.Readability = value
		default:
			return policy, errors.New("readability must be balanced, text or lossless")
		}
	}
	return policy, nil
}

func resolveDesktopCodec(img image.Image, requested string, quality int, policy desktopAutoPolicy) (*desktopCodecSelection, error) {
	if requested == "" {
		requested = "webp"
	}
	if requested != "auto" {
		switch requested {
		case "png":
			return &desktopCodecSelection{Requested: requested, Format: "png", Quality: 100}, nil
		case "jpeg", "webp":
			if quality <= 0 {
				quality = 75
			}
			return &desktopCodecSelection{Requested: requested, Format: requested, Quality: quality}, nil
		default:
			return nil, errors.New("unsupported desktop image format")
		}
	}
	readability := policy.Readability
	if readability == "" {
		readability = "balanced"
	}
	switch readability {
	case "balanced", "text", "lossless":
	default:
		return nil, errors.New("auto readability must be balanced, text or lossless")
	}
	stats := analyzeDesktopContent(img)
	selection := &desktopCodecSelection{
		Requested: "auto", DeadlineMS: int(policy.Deadline.Milliseconds()),
		TargetBytes: policy.TargetBytes, Readability: readability,
	}
	if readability == "lossless" {
		selection.Format, selection.Quality, selection.Reason = "png", 100, "lossless_readability"
		return selection, nil
	}
	uiLike := stats.FlatRatio >= 0.85
	if readability == "text" || uiLike {
		selection.Format, selection.Quality = "png", 100
		if readability == "text" {
			selection.Reason = "text_readability"
		} else {
			selection.Reason = "ui_flatness"
		}
		return selection, nil
	}
	if policy.TargetBytes > 0 && policy.TargetBytes <= 100_000 &&
		(policy.Deadline == 0 || policy.Deadline >= 450*time.Millisecond) {
		selection.Format, selection.Quality, selection.Reason = "webp", 75, "detail_byte_priority"
		return selection, nil
	}
	selection.Format, selection.Quality, selection.Reason = "jpeg", 80, "detail_latency_priority"
	return selection, nil
}

type desktopImageEncodeFunc func(context.Context, image.Image, string, int) ([]byte, string, error)

func encodeDesktopImageResolved(ctx context.Context, img image.Image, selection *desktopCodecSelection, encoder desktopImageEncodeFunc) ([]byte, string, error) {
	if selection == nil {
		return nil, "", errors.New("desktop image codec selection is required")
	}
	if encoder == nil {
		encoder = encodeDesktopImageContext
	}
	return encoder(ctx, img, selection.Format, selection.Quality)
}

// encodeDesktopImage returns encoded bytes and MIME type.
func encodeDesktopImage(img image.Image, format string, quality int) ([]byte, string, error) {
	return encodeDesktopImageContext(context.Background(), img, format, quality)
}

func encodeDesktopImageContext(ctx context.Context, img image.Image, format string, quality int) ([]byte, string, error) {
	var buf bytes.Buffer
	switch format {
	case "png":
		if err := png.Encode(&buf, img); err != nil {
			return nil, "", err
		}
		return buf.Bytes(), "image/png", nil
	case "jpeg":
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
			return nil, "", err
		}
		return buf.Bytes(), "image/jpeg", nil
	case "webp":
		if err := webp.EncodeContext(ctx, &buf, img, &webp.Options{
			Compression: webp.CompressionLossy, Quality: quality,
		}); err != nil {
			return nil, "", err
		}
		return buf.Bytes(), "image/webp", nil
	default:
		return nil, "", errors.New("unsupported desktop image format")
	}
}

const thumbWidth, thumbHeight = 32, 18

type thumbGrid [thumbWidth * thumbHeight]byte

// sampleThumb uses quantized luminance averages so tiny changes such as a
// blinking caret rarely affect settlement.
func sampleThumb(img image.Image) thumbGrid {
	in := toRGBA(img)
	w, h := in.Rect.Dx(), in.Rect.Dy()
	var cells thumbGrid
	for gy := range thumbHeight {
		y0, y1 := gy*h/thumbHeight, max((gy+1)*h/thumbHeight, gy*h/thumbHeight+1)
		for gx := range thumbWidth {
			x0, x1 := gx*w/thumbWidth, max((gx+1)*w/thumbWidth, gx*w/thumbWidth+1)
			var sum, n uint64
			stepX, stepY := max(1, (x1-x0)/8), max(1, (y1-y0)/8)
			for y := y0; y < y1 && y < h; y += stepY {
				row := in.Pix[y*in.Stride:]
				for x := x0; x < x1 && x < w; x += stepX {
					p := row[x*4:]
					sum += uint64(p[0])*299 + uint64(p[1])*587 + uint64(p[2])*114
					n++
				}
			}
			if n > 0 {
				cells[gy*thumbWidth+gx] = byte(sum/n/1000) >> 3
			}
		}
	}
	return cells
}
