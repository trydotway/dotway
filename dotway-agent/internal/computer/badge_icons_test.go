package computer

import (
	"image"
	"image/color"
	"io/fs"
	"strings"
	"testing"
	"time"
)

func TestBadgeIconsBundledAndVisible(t *testing.T) {
	files, err := fs.Glob(promptIcons, "brand/tabler/*.png")
	if err != nil || len(files) < 30 {
		t.Fatal("missing reviewed icon set", err, len(files))
	}
	for _, file := range files {
		name := strings.TrimSuffix(strings.TrimPrefix(file, "brand/tabler/"), ".png")
		t.Run(name, func(t *testing.T) {
			if !promptIconAvailable(name) {
				t.Fatal("unavailable")
			}
			im := image.NewRGBA(image.Rect(0, 0, 24, 24))
			paintBadgeIcon(im, name, image.Pt(12, 12), 17, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
			count := 0
			for y := 0; y < 24; y++ {
				for x := 0; x < 24; x++ {
					if im.RGBAAt(x, y).A > 40 {
						count++
					}
				}
			}
			if count < 10 || count > 250 {
				t.Fatal("invisible or solid rectangle", count)
			}
		})
	}
	p := goodPrompt()
	p.Icon = "https://example.org/image.png"
	if p.Validate() == nil {
		t.Fatal("external icon accepted")
	}
	p.Icon = "message-question"
	p.Options[0].Icon = "../dotway-logo"
	if p.Validate() == nil {
		t.Fatal("path accepted")
	}
	p.Options[0].Icon = "brand-openai"
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	p.Options[1].Icon = "brand-claude"
	for _, dpi := range []int{96, 144, 192} {
		b, err := newBadge(dpi)
		if err != nil {
			t.Fatal(err)
		}
		g, ok := goldenPromptLayout(image.Rect(0, 0, 1920, 1080), dpi, p, b)
		if !ok || !b.promptFits(p, g) {
			t.Fatal("icons clip", dpi)
		}
		base := b.paintTask(ControlObserving, time.Second, 0, "Waiting", false, true)
		im := b.paintPrompt(base, p, g, time.Second, true)
		if im.Bounds().Size() != g.chip.Size() {
			t.Fatal("layout resized")
		}
	}
}
