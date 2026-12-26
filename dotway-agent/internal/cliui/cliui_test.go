package cliui

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
	"time"
)

var ansi = regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]`)

func env(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestWordmarkRowsAlign(t *testing.T) {
	for i, row := range wordmark() {
		if got := len([]rune(row)); got != WordmarkWidth {
			t.Fatalf("row %d is %d columns, want %d", i, got, WordmarkWidth)
		}
	}
}

func TestBannerKeepsItsShapeAtEveryDepth(t *testing.T) {
	ascii := []string{"ASCII-ART"}
	var plain string
	for _, depth := range []ColorDepth{ColorNone, Color16, Color256, ColorTrue} {
		var out bytes.Buffer
		term := &Terminal{Out: &out, Interactive: true, Width: 80, Color: depth, Unicode: true}
		term.Banner(ascii, "tagline")
		if depth == ColorNone && strings.Contains(out.String(), "\x1b") {
			t.Fatal("colourless banner contains escape sequences")
		}
		if depth != ColorNone && !strings.Contains(out.String(), "\x1b[") {
			t.Fatalf("depth %d has no colour", depth)
		}
		text := ansi.ReplaceAllString(out.String(), "")
		if plain == "" {
			plain = text
		}
		if text != plain {
			t.Fatalf("depth %d changed the letters", depth)
		}
		for _, line := range strings.Split(text, "\n") {
			if len([]rune(line)) > 58 {
				t.Fatalf("line wider than the minimum terminal: %q", line)
			}
		}
	}
}

func TestBannerFallbacks(t *testing.T) {
	var narrow, ascii bytes.Buffer
	(&Terminal{Out: &narrow, Width: 57, Unicode: true}).Banner([]string{"ASCII-ART"}, "")
	if strings.Contains(narrow.String(), "█") || !strings.Contains(narrow.String(), "DOTWAY") {
		t.Fatalf("narrow banner: %q", narrow.String())
	}
	(&Terminal{Out: &ascii, Width: 80}).Banner([]string{"ASCII-ART"}, "")
	if !strings.Contains(ascii.String(), "ASCII-ART") {
		t.Fatalf("ASCII banner: %q", ascii.String())
	}
	for _, r := range ascii.String() {
		if r > 0x7e {
			t.Fatalf("ASCII banner contains %q", r)
		}
	}
}

func TestColorDepth(t *testing.T) {
	if nativeTrueColor {
		t.Skip("this platform reports 24-bit colour for every console")
	}
	for _, tc := range []struct {
		env  map[string]string
		ansi bool
		want ColorDepth
	}{
		{map[string]string{"TERM": "xterm-256color"}, true, Color256},
		{map[string]string{"TERM": "xterm-256color", "COLORTERM": "truecolor"}, true, ColorTrue},
		{map[string]string{"TERM": "xterm", "WT_SESSION": "x"}, true, ColorTrue},
		{map[string]string{"TERM": "xterm"}, true, Color16},
		{map[string]string{"TERM": "dumb", "COLORTERM": "truecolor"}, true, ColorNone},
		{map[string]string{"TERM": "xterm-256color", "NO_COLOR": "1"}, true, ColorNone},
		{map[string]string{"TERM": "xterm-256color"}, false, ColorNone},
	} {
		if got := colorDepth(env(tc.env), tc.ansi); got != tc.want {
			t.Errorf("%v ansi=%v: got %d want %d", tc.env, tc.ansi, got, tc.want)
		}
	}
}

func TestUnicodeAllowed(t *testing.T) {
	for _, tc := range []struct {
		env  map[string]string
		want bool
	}{
		{nil, true},
		{map[string]string{"LANG": "vi_VN.UTF-8"}, true},
		{map[string]string{"LANG": "C"}, true},
		{map[string]string{"LANG": "en_US.ISO-8859-1"}, false},
		{map[string]string{"LC_ALL": "en_US.utf8", "LANG": "en_US.ISO-8859-1"}, true},
		{map[string]string{"DOTWAY_ASCII": "1", "LANG": "en_US.UTF-8"}, false},
	} {
		if got := unicodeAllowed(env(tc.env)); got != tc.want {
			t.Errorf("%v: got %v", tc.env, got)
		}
	}
}

func TestProgressWithoutTerminalIsPlainLines(t *testing.T) {
	var out bytes.Buffer
	p := NewProgress(&Terminal{Out: &out, Width: 80})
	p.Start("Working")
	p.Done("Worked")
	p.Start("Next")
	p.Fail("Broke")
	p.Close()
	if want := "  - Working\n  + Worked\n  - Next\n  x Broke\n"; out.String() != want {
		t.Fatalf("got %q want %q", out.String(), want)
	}
}

func TestProgressRestoresTheCursor(t *testing.T) {
	var out bytes.Buffer
	p := NewProgress(&Terminal{Out: &out, Interactive: true, Width: 80, Color: ColorTrue, Unicode: true})
	p.Start("Working")
	time.Sleep(20 * time.Millisecond)
	p.Close()
	p.Close()
	text := out.String()
	if strings.LastIndex(text, "\x1b[?25h") < strings.LastIndex(text, "\x1b[?25l") {
		t.Fatalf("cursor stays hidden: %q", text)
	}
}

func TestRowsAlignVietnameseLabels(t *testing.T) {
	var out bytes.Buffer
	(&Terminal{Out: &out, Width: 80}).Rows([]Row{{Label: "Thiết bị", Value: "A"}, {Label: "Tự chạy nền", Value: "B"}})
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if a, b := len([]rune(lines[0])), len([]rune(lines[1])); a != b {
		t.Fatalf("columns differ: %q", lines)
	}
}
