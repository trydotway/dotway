package desktopruntime

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
	"time"
)

func nativeFixture(w, h int, format PixelFormat) NativeFrame {
	stride := w * 4
	pixels := make([]byte, stride*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := y*stride + x*4
			r, g, b := byte(x*40+y*7+1), byte(x*3+y*50+2), byte(x*9+y*11+3)
			if format == PixelBGRA8 {
				pixels[i], pixels[i+1], pixels[i+2], pixels[i+3] = b, g, r, 17
			} else {
				pixels[i], pixels[i+1], pixels[i+2], pixels[i+3] = r, g, b, 17
			}
		}
	}
	return NativeFrame{
		TargetID: "target", SessionGeneration: 3, TopologyGeneration: 5,
		Bounds: Rect{X: -20, Y: 10, Width: w, Height: h},
		Width:  w, Height: h, Stride: stride, Pixels: pixels,
		Format: format, ColorSpace: ColorSRGB, CapturedAt: time.Unix(100, 0),
		Initialized: true,
	}
}

func categoryOf(err error) string {
	if e, ok := err.(*Error); ok {
		return e.Category
	}
	return ""
}

func TestValidateNativeFrameRejectsMalformedAndPolicyStates(t *testing.T) {
	now := time.Unix(101, 0)
	base := nativeFixture(4, 3, PixelRGBA8)

	tests := []struct {
		name string
		edit func(*NativeFrame)
		cat  string
	}{
		{"uninitialized", func(f *NativeFrame) { f.Initialized = false }, "FRAME_INVALID"},
		{"protected", func(f *NativeFrame) { f.Protected = true }, "PROTECTED_CONTENT"},
		{"wrong target", func(f *NativeFrame) { f.TargetID = "other" }, "TARGET_CHANGED"},
		{"wrong session", func(f *NativeFrame) { f.SessionGeneration++ }, "TARGET_CHANGED"},
		{"wrong topology", func(f *NativeFrame) { f.TopologyGeneration++ }, "TARGET_CHANGED"},
		{"short stride", func(f *NativeFrame) { f.Stride = f.Width*4 - 1 }, "FRAME_INVALID"},
		{"short payload", func(f *NativeFrame) { f.Pixels = f.Pixels[:len(f.Pixels)-1] }, "FRAME_INVALID"},
		{"bad format", func(f *NativeFrame) { f.Format = "rgb565" }, "FRAME_INVALID"},
		{"hdr10", func(f *NativeFrame) { f.ColorSpace = ColorHDR10 }, "UNSUPPORTED_TARGET"},
		{"scrgb", func(f *NativeFrame) { f.ColorSpace = ColorSCRGB }, "UNSUPPORTED_TARGET"},
		{"unknown color", func(f *NativeFrame) { f.ColorSpace = "display-p3" }, "UNSUPPORTED_TARGET"},
		{"no timestamp", func(f *NativeFrame) { f.CapturedAt = time.Time{} }, "FRAME_INVALID"},
		{"future timestamp", func(f *NativeFrame) { f.CapturedAt = now.Add(2 * time.Second) }, "FRAME_INVALID"},
		{"stale", func(f *NativeFrame) { f.CapturedAt = now.Add(-3 * time.Second) }, "FRAME_NOT_FRESH"},
		{"bad rotation", func(f *NativeFrame) { f.Rotation = 45 }, "FRAME_INVALID"},
		{"wrong rotated bounds", func(f *NativeFrame) {
			f.Rotation = 90
		}, "FRAME_INVALID"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := base
			f.Pixels = append([]byte(nil), base.Pixels...)
			tc.edit(&f)
			err := ValidateNativeFrame(f, 32<<20, "target", 3, 5, now, 2*time.Second)
			if err == nil || categoryOf(err) != tc.cat {
				t.Fatalf("err=%v category=%q want=%q", err, categoryOf(err), tc.cat)
			}
		})
	}
}

func TestLegitimateBlackFrameIsValidAndAlphaNormalizes(t *testing.T) {
	now := time.Unix(101, 0)
	f := NativeFrame{
		TargetID: "target", SessionGeneration: 1, TopologyGeneration: 1,
		Bounds: Rect{X: 0, Y: 0, Width: 4, Height: 3},
		Width:  4, Height: 3, Stride: 16, Pixels: make([]byte, 48),
		Format: PixelRGBA8, ColorSpace: ColorSRGB, CapturedAt: now,
		Initialized: true,
	}
	got, err := ProcessNativeFrame(f, "target", 1, 1, nil, Output{Format: "raw_rgba8"}, 32<<20, now, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Bytes) != 48 {
		t.Fatalf("len=%d", len(got.Bytes))
	}
	for i := 0; i < len(got.Bytes); i += 4 {
		if got.Bytes[i] != 0 || got.Bytes[i+1] != 0 || got.Bytes[i+2] != 0 || got.Bytes[i+3] != 255 {
			t.Fatalf("pixel %d=%v", i/4, got.Bytes[i:i+4])
		}
	}
}

func TestBGRAConvertsToCanonicalRGBA(t *testing.T) {
	now := time.Unix(101, 0)
	f := nativeFixture(2, 1, PixelBGRA8)
	got, err := ProcessNativeFrame(f, "target", 3, 5, nil, Output{Format: "raw_rgba8"}, 32<<20, now, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	want := []byte{
		1, 2, 3, 255,
		41, 5, 12, 255,
	}
	if !bytes.Equal(got.Bytes, want) {
		t.Fatalf("got=%v want=%v", got.Bytes, want)
	}
}

func TestRotationNormalization(t *testing.T) {
	now := time.Unix(101, 0)
	makeFrame := func(rotation int) NativeFrame {
		// Red channel is 1..6 in row-major order.
		pix := make([]byte, 2*3*4)
		for i := 0; i < 6; i++ {
			pix[i*4], pix[i*4+3] = byte(i+1), 255
		}
		w, h := 2, 3
		bw, bh := w, h
		if rotation == 90 || rotation == 270 {
			bw, bh = h, w
		}
		return NativeFrame{
			TargetID: "target", SessionGeneration: 1, TopologyGeneration: 1,
			Bounds: Rect{X: -5, Y: 7, Width: bw, Height: bh},
			Width:  w, Height: h, Stride: w * 4, Pixels: pix,
			Format: PixelRGBA8, ColorSpace: ColorSRGB, Rotation: rotation,
			CapturedAt: now, Initialized: true,
		}
	}
	tests := []struct {
		rotation int
		want     []byte
	}{
		{0, []byte{1, 2, 3, 4, 5, 6}},
		{90, []byte{5, 3, 1, 6, 4, 2}},
		{180, []byte{6, 5, 4, 3, 2, 1}},
		{270, []byte{2, 4, 6, 1, 3, 5}},
	}
	for _, tc := range tests {
		t.Run(string(rune('A'+tc.rotation/90)), func(t *testing.T) {
			f := makeFrame(tc.rotation)
			got, err := ProcessNativeFrame(f, "target", 1, 1, nil, Output{Format: "raw_rgba8"}, 32<<20, now, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			var red []byte
			for i := 0; i < len(got.Bytes); i += 4 {
				red = append(red, got.Bytes[i])
			}
			if !bytes.Equal(red, tc.want) {
				t.Fatalf("rotation=%d red=%v want=%v", tc.rotation, red, tc.want)
			}
		})
	}
}

func TestCropResizeTransformAndNegativeOrigin(t *testing.T) {
	now := time.Unix(101, 0)
	f := nativeFixture(100, 50, PixelRGBA8)
	f.Bounds = Rect{X: -300, Y: -100, Width: 100, Height: 50}
	region := Rect{X: -280, Y: -90, Width: 40, Height: 20}
	got, err := ProcessNativeFrame(
		f, "target", 3, 5, &region,
		Output{Format: "raw_rgba8", MaxWidth: 20, MaxHeight: 20},
		32<<20, now, time.Second,
	)
	if err != nil {
		t.Fatal(err)
	}
	if got.Source != region || got.Width != 20 || got.Height != 10 || got.TransformScaleX != 2 || got.TransformScaleY != 2 {
		t.Fatalf("got=%#v", got)
	}
	x, y, ok := MapImagePoint(got.Source, got.Width, got.Height, 0, 0)
	if !ok || x != -280 || y != -90 {
		t.Fatalf("origin map=%d,%d ok=%v", x, y, ok)
	}
	x, y, ok = MapImagePoint(got.Source, got.Width, got.Height, 19, 9)
	if !ok || x != -242 || y != -72 {
		t.Fatalf("last map=%d,%d ok=%v", x, y, ok)
	}
	if _, _, ok := MapImagePoint(got.Source, got.Width, got.Height, 20, 0); ok {
		t.Fatal("out-of-image coordinate accepted")
	}
}

func TestCropRejectsOutsideTarget(t *testing.T) {
	now := time.Unix(101, 0)
	f := nativeFixture(10, 10, PixelRGBA8)
	region := Rect{X: f.Bounds.X - 1, Y: f.Bounds.Y, Width: 2, Height: 2}
	_, err := ProcessNativeFrame(f, "target", 3, 5, &region, Output{}, 32<<20, now, time.Second)
	if err == nil || categoryOf(err) != "INVALID_REQUEST" {
		t.Fatalf("err=%v", err)
	}
}

func TestPNGAndJPEGDecodeToDeclaredDimensions(t *testing.T) {
	now := time.Unix(101, 0)
	f := nativeFixture(80, 40, PixelRGBA8)
	for _, out := range []Output{
		{Format: "png", MaxWidth: 40, MaxHeight: 40},
		{Format: "jpeg", MaxWidth: 40, MaxHeight: 40, Quality: 82},
	} {
		got, err := ProcessNativeFrame(f, "target", 3, 5, nil, out, 32<<20, now, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		var decoded image.Image
		switch out.Format {
		case "png":
			decoded, err = png.Decode(bytes.NewReader(got.Bytes))
		case "jpeg":
			decoded, err = jpeg.Decode(bytes.NewReader(got.Bytes))
		}
		if err != nil {
			t.Fatalf("%s decode: %v", out.Format, err)
		}
		if decoded.Bounds().Dx() != got.Width || decoded.Bounds().Dy() != got.Height {
			t.Fatalf("%s declared=%dx%d decoded=%v", out.Format, got.Width, got.Height, decoded.Bounds())
		}
	}
}

// TestNormalizeRegionMatchesPixelDefinition compares every rotation, format
// and crop with the definition of the transform, one pixel at a time.
func TestNormalizeRegionMatchesPixelDefinition(t *testing.T) {
	const w, h, padding = 9, 6, 12
	pixels := make([]byte, (w*4+padding)*h)
	for i := range pixels {
		pixels[i] = byte(i*31 + i/7)
	}
	for _, format := range []PixelFormat{PixelRGBA8, PixelBGRA8} {
		for _, rotation := range []int{0, 90, 180, 270} {
			bounds := Rect{X: -5, Y: 40, Width: w, Height: h}
			if rotation == 90 || rotation == 270 {
				bounds.Width, bounds.Height = h, w
			}
			f := NativeFrame{Bounds: bounds, Width: w, Height: h, Stride: w*4 + padding, Pixels: pixels, Format: format, Rotation: rotation}
			want := image.NewRGBA(image.Rect(0, 0, bounds.Width, bounds.Height))
			for y := 0; y < h; y++ {
				for x := 0; x < w; x++ {
					i := y*f.Stride + x*4
					c := color.RGBA{R: pixels[i], G: pixels[i+1], B: pixels[i+2], A: 0xff}
					if format == PixelBGRA8 {
						c.R, c.B = c.B, c.R
					}
					switch rotation {
					case 0:
						want.SetRGBA(x, y, c)
					case 90:
						want.SetRGBA(h-1-y, x, c)
					case 180:
						want.SetRGBA(w-1-x, h-1-y, c)
					case 270:
						want.SetRGBA(y, w-1-x, c)
					}
				}
			}
			for x := 0; x < bounds.Width; x++ {
				for y := 0; y < bounds.Height; y++ {
					region := Rect{X: bounds.X + x, Y: bounds.Y + y, Width: bounds.Width - x, Height: bounds.Height - y}
					got := normalizeRegion(f, region)
					for gy := 0; gy < region.Height; gy++ {
						for gx := 0; gx < region.Width; gx++ {
							if got.RGBAAt(gx, gy) != want.RGBAAt(x+gx, y+gy) {
								t.Fatalf("%s rotation %d region %+v differs at (%d,%d)", format, rotation, region, gx, gy)
							}
						}
					}
				}
			}
		}
	}
}

func TestReturnedRawBytesAreIndependent(t *testing.T) {
	now := time.Unix(101, 0)
	f := nativeFixture(16, 8, PixelRGBA8)
	first, err := ProcessNativeFrame(f, "target", 3, 5, nil, Output{}, 32<<20, now, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	want := append([]byte(nil), first.Bytes...)
	first.Bytes[0] ^= 0xff
	second, err := ProcessNativeFrame(f, "target", 3, 5, nil, Output{}, 32<<20, now, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(second.Bytes, want) {
		t.Fatal("caller mutation leaked into later frame")
	}
}

func TestResizeAreaKnownAverage(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 2, 2))
	src.SetRGBA(0, 0, color.RGBA{R: 0, G: 0, B: 0, A: 255})
	src.SetRGBA(1, 0, color.RGBA{R: 100, G: 100, B: 100, A: 255})
	src.SetRGBA(0, 1, color.RGBA{R: 200, G: 200, B: 200, A: 255})
	src.SetRGBA(1, 1, color.RGBA{R: 100, G: 100, B: 100, A: 255})
	got := resizeArea(src, 1, 1)
	p := got.RGBAAt(0, 0)
	if p.R != 100 || p.G != 100 || p.B != 100 || p.A != 255 {
		t.Fatalf("average=%v", p)
	}
}

func TestLargeGeometryWithinPixelCap(t *testing.T) {
	now := time.Unix(101, 0)
	for _, size := range []struct{ w, h int }{
		{1920, 1080}, {2560, 1440}, {3840, 2160}, {5120, 2880},
	} {
		f := NativeFrame{
			TargetID: "target", SessionGeneration: 1, TopologyGeneration: 1,
			Bounds: Rect{Width: size.w, Height: size.h},
			Width:  size.w, Height: size.h, Stride: size.w * 4,
			Pixels: make([]byte, size.w*size.h*4),
			Format: PixelRGBA8, ColorSpace: ColorSRGB, CapturedAt: now, Initialized: true,
		}
		got, err := ProcessNativeFrame(f, "target", 1, 1, nil, Output{Format: "raw_rgba8"}, 32<<20, now, time.Second)
		if err != nil {
			t.Fatalf("%dx%d: %v", size.w, size.h, err)
		}
		if got.Width != size.w || got.Height != size.h || len(got.Bytes) != size.w*size.h*4 {
			t.Fatalf("%dx%d output mismatch", size.w, size.h)
		}
	}
}
