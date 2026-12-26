package tools

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestActScrollMatchesTheOriginal compares the port with OpenSky's own
// function on the same pictures. Set DOTWAY_OPENSKY to a checkout to run it.
func TestActScrollMatchesTheOriginal(t *testing.T) {
	source := os.Getenv("DOTWAY_OPENSKY")
	if source == "" {
		t.Skip("set DOTWAY_OPENSKY to a checkout of OpenSky")
	}
	random := rand.New(rand.NewPCG(14, 2026))
	const w, h = 480, 270
	type trial struct {
		X, Y float64
		DY   int
	}
	var trials []trial
	var pictures bytes.Buffer
	var got []bool
	for n := range 240 {
		pane := image.Rect(random.IntN(200), random.IntN(60), 260+random.IntN(220), 150+random.IntN(120))
		lines, width := 6+random.IntN(12), 1+random.IntN(7)
		page := make([][]image.Rectangle, 200)
		for row := range page {
			for word := range width {
				x := 4 + word*34
				page[row] = append(page[row], image.Rect(x, 0, x+6+random.IntN(26), 3+random.IntN(4)))
			}
		}
		paint := func(offset int, extra bool) *image.RGBA {
			img := image.NewRGBA(image.Rect(0, 0, w, h))
			draw.Draw(img, img.Rect, image.NewUniform(color.RGBA{225, 228, 232, 255}), image.Point{}, draw.Src)
			sub := img.SubImage(pane).(*image.RGBA)
			draw.Draw(sub, pane, image.White, image.Point{}, draw.Src)
			for row, words := range page {
				for _, word := range words {
					draw.Draw(sub, word.Add(pane.Min).Add(image.Pt(0, row*lines-offset)), image.NewUniform(color.RGBA{uint8(row * 3), 20, 60, 255}), image.Point{}, draw.Src)
				}
			}
			if extra {
				draw.Draw(img, image.Rect(2, 2, 60, 20), image.Black, image.Point{}, draw.Src)
			}
			return img
		}
		from := 400 + random.IntN(300)
		shift := random.IntN(pane.Dy()) - pane.Dy()/3
		if n%6 == 0 {
			shift = 0
		}
		before, after := paint(from, false), paint(from+shift, n%5 == 0)
		one := trial{float64(pane.Min.X+random.IntN(pane.Dx())) * 1000 / w, float64(pane.Min.Y+random.IntN(pane.Dy())) * 1000 / h, 100}
		if random.IntN(3) == 0 {
			one.DY = -100
		}
		trials = append(trials, one)
		pictures.Write(before.Pix)
		pictures.Write(after.Pix)
		got = append(got, actScrollMoved(before, after, one.X, one.Y, one.DY))
	}
	dir := t.TempDir()
	list, _ := json.Marshal(trials)
	script := `const { scrollMoved } = require(process.argv[2]); const fs = require("fs");
const all = fs.readFileSync(process.argv[3]), size = 480 * 270 * 4;
const picture = (n) => ({ width: 480, height: 270, bytes: all.subarray(n * size, (n + 1) * size) });
console.log(JSON.stringify(JSON.parse(process.argv[4]).map((t, n) => scrollMoved(picture(2 * n), picture(2 * n + 1), { x: t.X, y: t.Y, dy: t.DY }))));`
	for name, content := range map[string][]byte{"run.js": []byte(script), "pictures": pictures.Bytes()} {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := exec.Command("node", filepath.Join(dir, "run.js"), filepath.Join(source, "app/controls/outcome.js"), filepath.Join(dir, "pictures"), string(list)).Output()
	if err != nil {
		t.Fatal(err)
	}
	var want []bool
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	moved, wrong := 0, 0
	for i := range want {
		if want[i] {
			moved++
		}
		if want[i] != got[i] {
			wrong++
			t.Errorf("trial %d: port %v, original %v", i, got[i], want[i])
		}
	}
	t.Logf("%d of %d trials moved, %d differ", moved, len(want), wrong)
}
