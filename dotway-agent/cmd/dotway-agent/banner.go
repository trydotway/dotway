package main

import (
	"io"
	"os"
	"strings"
)

// DOTWAY glyphs in plain ASCII so they render on every supported console.
var bannerGlyphs = [...][5]string{
	{` ____  `, `|  _ \ `, `| | | |`, `| |_| |`, `|____/ `},
	{`  ___  `, ` / _ \ `, `| | | |`, `| |_| |`, ` \___/ `},
	{` _____ `, `|_   _|`, `  | |  `, `  | |  `, `  |_|  `},
	{`__        __`, `\ \      / /`, ` \ \ /\ / / `, `  \ V  V /  `, `   \_/\_/   `},
	{`    _    `, `   / \   `, `  / _ \  `, ` / ___ \ `, `/_/   \_\`},
	{`__   __`, `\ \ / /`, ` \ V / `, `  | |  `, `  |_|  `},
}

func bannerLines() []string {
	lines := make([]string, len(bannerGlyphs[0]))
	for row := range lines {
		parts := make([]string, len(bannerGlyphs))
		for i, glyph := range bannerGlyphs {
			parts[i] = glyph[row]
		}
		lines[row] = strings.TrimRight(strings.Join(parts, " "), " ")
	}
	return lines
}

func writeBanner(w io.Writer) {
	_, _ = io.WriteString(w, strings.Join(bannerLines(), "\n")+"\n")
}

// interactiveOutput reports whether human-only decoration may be written.
// The banner is shown only on a terminal, never on pipes or files, and can be
// disabled with DOTWAY_NO_BANNER or TERM=dumb. Machine-readable commands never
// call writeBanner regardless of this result.
func interactiveOutput(f *os.File) bool {
	if strings.TrimSpace(os.Getenv("DOTWAY_NO_BANNER")) != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
