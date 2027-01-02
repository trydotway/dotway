package computer

import (
	"strings"
	"sync"
	"unicode"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/text/unicode/norm"
)

// Always use the embedded Inter family so the same Vietnamese glyphs and
// metrics are available across operating systems, including minimal Linux.
var titleFont = sync.OnceValues(func() (*opentype.Font, error) {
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
