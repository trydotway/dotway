package computer

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/text/unicode/norm"
)

// The built-in font has no Vietnamese letters, so "Tạo đơn hàng" would show
// boxes. The title takes a font that every system brings along instead.
var titleFont = sync.OnceValues(func() (*opentype.Font, error) {
	root := os.Getenv("SystemRoot")
	if root == "" {
		root = `C:\Windows`
	}
	for _, path := range []string{
		filepath.Join(root, "Fonts", "segoeui.ttf"), filepath.Join(root, "Fonts", "arial.ttf"), filepath.Join(root, "Fonts", "tahoma.ttf"),
		"/System/Library/Fonts/Supplemental/Arial.ttf", "/Library/Fonts/Arial.ttf",
		"/usr/share/fonts/truetype/noto/NotoSans-Regular.ttf", "/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf",
		"/usr/share/fonts/truetype/liberation/LiberationSans-Regular.ttf", "/usr/share/fonts/dejavu/DejaVuSans.ttf",
	} {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if f, err := opentype.Parse(raw); err == nil && hasLetters(f, "ạơệộữỹĐđ") {
			return f, nil
		}
	}
	return badgeFont()
})

func hasLetters(f *opentype.Font, letters string) bool {
	var buf sfnt.Buffer
	for _, r := range letters {
		if index, err := f.GlyphIndex(&buf, r); err != nil || index == 0 {
			return false
		}
	}
	return true
}

// drawableTitle writes letters that the font lacks without their marks, and
// leaves out what it cannot show at all.
func drawableTitle(face font.Face, title string) string {
	known := func(r rune) bool { _, _, ok := face.GlyphBounds(r); return ok }
	var out strings.Builder
	for _, r := range norm.NFC.String(title) {
		if known(r) {
			out.WriteRune(r)
			continue
		}
		switch r {
		case 'đ':
			r = 'd'
		case 'Đ':
			r = 'D'
		}
		for _, part := range norm.NFD.String(string(r)) {
			if !unicode.Is(unicode.Mn, part) && known(part) {
				out.WriteRune(part)
			}
		}
	}
	return strings.TrimSpace(out.String())
}
