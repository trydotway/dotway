package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The switch shows these sentences next to translated words, so a person who
// chose Vietnamese must not get half of the window in English.
func TestStateAndFailureTextsAreTranslated(t *testing.T) {
	catalog, err := os.ReadFile("frontend/src/i18n.ts")
	if err != nil {
		t.Fatal(err)
	}
	for file, pattern := range map[string]string{
		"internal/agentctl/controller.go": `return "([A-Z][^"]+)"(?:, "([A-Z][^"]+)")?`,
		"internal/agentctl/connection.go": `return "([A-Z][^"]+)"`,
		"uiservice.go":                    `(?:Detail|State)(?::\s*| = )"([A-Z][^"]+)"`,
	} {
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		found := 0
		for _, match := range regexp.MustCompile(pattern).FindAllStringSubmatch(string(source), -1) {
			for _, text := range match[1:] {
				if text == "" || strings.HasPrefix(text, "Agent action failed") {
					continue
				}
				found++
				if !strings.Contains(string(catalog), "  \""+text+"\":") {
					t.Errorf("%s: no Vietnamese text for %q", file, text)
				}
			}
		}
		if found < 5 {
			t.Errorf("%s: the pattern found only %d texts", file, found)
		}
	}
}
