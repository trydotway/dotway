package computer

import (
	"image"
	"image/color"
	"image/draw"
	"testing"
)

func labelledDXGIFrame(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var n uint8 = 1
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: n, A: 255})
			n++
		}
	}
	return img
}

func redMatrix(img *image.RGBA) [][]uint8 {
	out := make([][]uint8, img.Bounds().Dy())
	for y := range out {
		out[y] = make([]uint8, img.Bounds().Dx())
		for x := range out[y] {
			out[y][x] = img.RGBAAt(x, y).R
		}
	}
	return out
}

func TestNormalizeDXGIFrameRotation(t *testing.T) {
	src := labelledDXGIFrame(3, 2) // rows: 1 2 3 / 4 5 6
	tests := []struct {
		name     string
		rotation uint32
		want     [][]uint8
	}{
		{"identity", dxgiRotationIdentity, [][]uint8{{1, 2, 3}, {4, 5, 6}}},
		{"rotate90", dxgiRotation90, [][]uint8{{4, 1}, {5, 2}, {6, 3}}},
		{"rotate180", dxgiRotation180, [][]uint8{{6, 5, 4}, {3, 2, 1}}},
		{"rotate270", dxgiRotation270, [][]uint8{{3, 6}, {2, 5}, {1, 4}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := normalizeDXGIFrame(src, tc.rotation)
			if err != nil {
				t.Fatal(err)
			}
			matrix := redMatrix(got)
			if len(matrix) != len(tc.want) {
				t.Fatalf("height=%d want=%d matrix=%v", len(matrix), len(tc.want), matrix)
			}
			for y := range tc.want {
				if len(matrix[y]) != len(tc.want[y]) {
					t.Fatalf("row %d width=%d want=%d", y, len(matrix[y]), len(tc.want[y]))
				}
				for x := range tc.want[y] {
					if matrix[y][x] != tc.want[y][x] {
						t.Fatalf("pixel %d,%d=%d want=%d matrix=%v", x, y, matrix[y][x], tc.want[y][x], matrix)
					}
				}
			}
		})
	}
}

func TestDXGITextureRegionMatchesFullFrameRotation(t *testing.T) {
	texture := image.NewRGBA(image.Rect(0, 0, 11, 7))
	for i := range texture.Pix {
		texture.Pix[i] = byte(i*37 + i/4)
	}
	for _, rotation := range []uint32{dxgiRotationUnspecified, dxgiRotationIdentity, dxgiRotation90, dxgiRotation180, dxgiRotation270} {
		full, err := normalizeDXGIFrame(texture, rotation)
		if err != nil {
			t.Fatal(err)
		}
		size := full.Bounds().Size()
		for x1 := 0; x1 < size.X; x1++ {
			for y1 := 0; y1 < size.Y; y1++ {
				for x2 := x1 + 1; x2 <= size.X; x2 += 2 {
					for y2 := y1 + 1; y2 <= size.Y; y2 += 2 {
						local := image.Rect(x1, y1, x2, y2)
						region, ok := dxgiTextureRegion(local, texture.Bounds().Max, rotation)
						if !ok {
							t.Fatalf("rotation %d refused %v", rotation, local)
						}
						part := image.NewRGBA(image.Rect(0, 0, region.Dx(), region.Dy()))
						draw.Draw(part, part.Bounds(), texture, region.Min, draw.Src)
						got, err := normalizeDXGIFrame(part, rotation)
						if err != nil || got.Bounds().Size() != local.Size() {
							t.Fatalf("rotation %d %v: size %v err %v", rotation, local, got.Bounds(), err)
						}
						for y := 0; y < local.Dy(); y++ {
							for x := 0; x < local.Dx(); x++ {
								if got.RGBAAt(x, y) != full.RGBAAt(x1+x, y1+y) {
									t.Fatalf("rotation %d region %v differs at (%d,%d)", rotation, local, x, y)
								}
							}
						}
					}
				}
			}
		}
		if _, ok := dxgiTextureRegion(image.Rect(-1, 0, 3, 3), texture.Bounds().Max, rotation); ok {
			t.Fatalf("rotation %d accepted a region outside the output", rotation)
		}
	}
	if _, ok := dxgiTextureRegion(image.Rect(0, 0, 1, 1), texture.Bounds().Max, 9); ok {
		t.Fatal("unknown rotation accepted")
	}
}
