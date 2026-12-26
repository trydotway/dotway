package cliui

import "strings"

// Block letters: D, O, T, W, A, Y. Solid blocks are the face of a letter, the
// line characters are its shadow.
var blockGlyphs = [][6]string{
	{"██████╗ ", "██╔══██╗", "██║  ██║", "██║  ██║", "██████╔╝", "╚═════╝ "},
	{" ██████╗ ", "██╔═══██╗", "██║   ██║", "██║   ██║", "╚██████╔╝", " ╚═════╝ "},
	{"████████╗", "╚══██╔══╝", "   ██║   ", "   ██║   ", "   ██║   ", "   ╚═╝   "},
	{"██╗    ██╗", "██║    ██║", "██║ █╗ ██║", "██║███╗██║", "╚███╔███╔╝", " ╚══╝╚══╝ "},
	{" █████╗ ", "██╔══██╗", "███████║", "██╔══██║", "██║  ██║", "╚═╝  ╚═╝"},
	{"██╗   ██╗", "╚██╗ ██╔╝", " ╚████╔╝ ", "  ╚██╔╝  ", "   ██║   ", "   ╚═╝   "},
}

// WordmarkWidth is the widest wordmark row in columns.
const WordmarkWidth = 53

const wordmarkMargin = 2

func wordmark() [6]string {
	var rows [6]string
	for i := range rows {
		var row strings.Builder
		for _, glyph := range blockGlyphs {
			row.WriteString(glyph[i])
		}
		rows[i] = row.String()
	}
	return rows
}

// Banner prints the DOTWAY wordmark and one line under it. asciiArt is the
// plain wordmark for terminals that cannot show block letters.
func (t *Terminal) Banner(asciiArt []string, tagline string) {
	switch {
	case t.Width < WordmarkWidth+wordmarkMargin+3:
		t.Println("")
		t.Println(t.Paint(Brand, t.Symbol("◆", "*")) + " " + t.Paint(Strong, "DOTWAY"))
	case !t.Unicode:
		t.Println("")
		for _, row := range asciiArt {
			t.Println(t.Paint(Brand, row))
		}
	default:
		t.Println("")
		for _, row := range wordmark() {
			t.Println(t.gradient(strings.TrimRight(row, " ")))
		}
	}
	if tagline != "" {
		t.Println(t.Paint(Muted, tagline))
	}
	t.Println("")
}

// gradient colours one wordmark row from light to deep amber. Runs of equal
// colour share one sequence to keep the output small.
func (t *Terminal) gradient(row string) string {
	if t.Color == ColorNone {
		return row
	}
	if t.Color == Color16 {
		return t.Paint(Brand, row)
	}
	var out strings.Builder
	last := ""
	for column, char := range []rune(row) {
		if char != ' ' {
			at := float64(column) / float64(WordmarkWidth-1)
			var color rgb
			if at < 0.5 {
				color = mix(brandLight, brandMain, at*2)
			} else {
				color = mix(brandMain, brandDeep, at*2-1)
			}
			if char != '█' {
				color = mix(color, rgb{0x5a, 0x3a, 0x1c}, 0.55)
			}
			if sequence := t.foreground(color, ""); sequence != last {
				out.WriteString(sequence)
				last = sequence
			}
		}
		out.WriteRune(char)
	}
	out.WriteString(reset)
	return out.String()
}
