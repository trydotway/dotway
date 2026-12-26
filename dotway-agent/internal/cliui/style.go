package cliui

import (
	"fmt"
	"strings"
)

type rgb struct{ r, g, b uint8 }

// Brand amber, from the Dotway website and Portal palette.
var (
	brandLight = rgb{0xff, 0xc4, 0x6b}
	brandMain  = rgb{0xff, 0x98, 0x00}
	brandDeep  = rgb{0xd9, 0x62, 0x0b}
)

// Tone is a meaning, not a colour, so every depth can choose its own.
type Tone int

const (
	Plain Tone = iota
	Strong
	Muted
	Brand
	Good
	Warn
	Bad
)

const reset = "\x1b[0m"

func (t *Terminal) sequence(tone Tone) string {
	if t.Color == ColorNone || tone == Plain {
		return ""
	}
	switch tone {
	case Strong:
		return "\x1b[1m"
	case Muted:
		if t.Color == Color16 {
			return "\x1b[2m"
		}
		return "\x1b[38;5;244m"
	case Brand:
		return t.foreground(brandMain, "\x1b[33m")
	case Good:
		return t.foreground(rgb{0x3f, 0xb9, 0x50}, "\x1b[32m")
	case Warn:
		return t.foreground(rgb{0xe3, 0xa0, 0x08}, "\x1b[33m")
	case Bad:
		return t.foreground(rgb{0xf0, 0x52, 0x52}, "\x1b[31m")
	}
	return ""
}

func (t *Terminal) foreground(c rgb, basic string) string {
	switch t.Color {
	case ColorTrue:
		return fmt.Sprintf("\x1b[38;2;%d;%d;%dm", c.r, c.g, c.b)
	case Color256:
		return fmt.Sprintf("\x1b[38;5;%dm", c.cube())
	case Color16:
		return basic
	}
	return ""
}

// cube maps a colour to the 6x6x6 section of the 256-colour palette.
func (c rgb) cube() int {
	level := func(v uint8) int {
		if v < 48 {
			return 0
		}
		if v < 115 {
			return 1
		}
		return (int(v) - 35) / 40
	}
	return 16 + 36*level(c.r) + 6*level(c.g) + level(c.b)
}

func mix(a, b rgb, at float64) rgb {
	channel := func(x, y uint8) uint8 { return uint8(float64(x) + (float64(y)-float64(x))*at + 0.5) }
	return rgb{channel(a.r, b.r), channel(a.g, b.g), channel(a.b, b.b)}
}

// Paint wraps text in a tone, or returns it unchanged without colour.
func (t *Terminal) Paint(tone Tone, text string) string {
	sequence := t.sequence(tone)
	if sequence == "" || text == "" {
		return text
	}
	return sequence + text + reset
}

// Symbol picks the ASCII form when the terminal cannot show the first one.
func (t *Terminal) Symbol(unicode, ascii string) string {
	if t.Unicode {
		return unicode
	}
	return ascii
}

// Println writes one line with the standard left margin.
func (t *Terminal) Println(text string) {
	if text != "" {
		text = "  " + text
	}
	_, _ = fmt.Fprintln(t.Out, text)
}

// Row is one "label  value" line of a status card.
type Row struct {
	Label, Value string
	Tone         Tone
}

// Rows prints aligned rows. Labels are measured in characters, not bytes, so
// Vietnamese labels line up.
func (t *Terminal) Rows(rows []Row) {
	width := 0
	for _, row := range rows {
		if n := len([]rune(row.Label)); n > width {
			width = n
		}
	}
	for _, row := range rows {
		pad := strings.Repeat(" ", width-len([]rune(row.Label))+3)
		t.Println(t.Paint(Muted, row.Label) + pad + t.Paint(row.Tone, row.Value))
	}
}
