// Package cliui draws the human side of the Dotway command line. Nothing here
// is ever written to a pipe, a file or a machine-readable stream.
package cliui

import (
	"io"
	"os"
	"strings"
)

// ColorDepth is what the terminal can show, from none to 24-bit.
type ColorDepth int

const (
	ColorNone ColorDepth = iota
	Color16
	Color256
	ColorTrue
)

const defaultWidth = 80

// Terminal describes one output stream.
type Terminal struct {
	Out         io.Writer
	Interactive bool // Out is a terminal
	Input       bool // stdin is a terminal, so questions can be answered
	Width       int
	Color       ColorDepth
	Unicode     bool
}

// Detect inspects the real streams and environment.
func Detect(out, in *os.File) *Terminal {
	width, tty := terminalSize(out)
	t := &Terminal{Out: out, Interactive: tty, Width: width}
	if in != nil {
		_, t.Input = terminalSize(in)
		if !t.Input {
			t.Input = isTerminalInput(in)
		}
	}
	if !tty {
		t.Width = defaultWidth
		return t
	}
	if t.Width <= 0 {
		t.Width = defaultWidth
	}
	t.Unicode = unicodeAllowed(os.Getenv)
	t.Color = colorDepth(os.Getenv, enableANSI(out))
	return t
}

func colorDepth(getenv func(string) string, ansi bool) ColorDepth {
	term := strings.ToLower(getenv("TERM"))
	if !ansi || getenv("NO_COLOR") != "" || term == "dumb" {
		return ColorNone
	}
	switch strings.ToLower(getenv("COLORTERM")) {
	case "truecolor", "24bit":
		return ColorTrue
	}
	if getenv("WT_SESSION") != "" || nativeTrueColor {
		return ColorTrue
	}
	if strings.Contains(term, "direct") || strings.Contains(term, "kitty") || strings.Contains(term, "ghostty") {
		return ColorTrue
	}
	if strings.Contains(term, "256color") {
		return Color256
	}
	return Color16
}

// unicodeAllowed is false only when the user asked for ASCII or the locale
// names another character set. An unset or "C" locale says nothing about the
// terminal, which is almost always UTF-8 today.
func unicodeAllowed(getenv func(string) string) bool {
	if getenv("DOTWAY_ASCII") == "1" || strings.EqualFold(getenv("TERM"), "dumb") {
		return false
	}
	for _, key := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		value := strings.ToLower(getenv(key))
		if value == "" {
			continue
		}
		_, charset, named := strings.Cut(value, ".")
		return !named || strings.HasPrefix(charset, "utf-8") || strings.HasPrefix(charset, "utf8")
	}
	return true
}
