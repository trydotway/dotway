package service

import (
	"path/filepath"
	"strings"
	"testing"
)

func plist(arguments string) []byte {
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
<key>Label</key><string>dev.dotway.agent</string>
` + arguments + `
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
</dict>
</plist>`)
}

func TestParseLaunchdRegistration(t *testing.T) {
	binary, state := filepath.Join(t.TempDir(), "R&D", "dotway-agent"), t.TempDir()
	escape := func(s string) string { return strings.ReplaceAll(s, "&", "&amp;") }
	valid := `<key>ProgramArguments</key><array><string>` + escape(binary) + `</string><string>service-run</string><string>--state-dir</string><string>` +
		escape(state) + `</string><string>--server</string><string>https://mcp.trydotway.com</string></array>`
	cfg, err := parseLaunchdRegistration(plist(valid))
	if err != nil || cfg.BinaryPath != binary || cfg.StateDir != state || cfg.ServerURL != "https://mcp.trydotway.com" {
		t.Fatalf("%+v %v", cfg, err)
	}
	for name, raw := range map[string][]byte{
		"no arguments":     plist(""),
		"two commands":     plist(valid + valid),
		"foreign command":  plist(`<key>ProgramArguments</key><array><string>/bin/sh</string><string>-c</string></array>`),
		"nested structure": plist(`<key>ProgramArguments</key><array><dict/></array>`),
		"not a plist":      []byte("not xml <"),
	} {
		if cfg, err := parseLaunchdRegistration(raw); err == nil {
			t.Errorf("%s accepted: %+v", name, cfg)
		}
	}
}
