package contracts

import (
	"fmt"
	"strings"
	"testing"
)

// Computer Use UX report 2026-12-20, issue 1: the desktop.use schema must
// describe contract 2 as the validator enforces it.
func TestDesktopUseSchemaDescribesContract2(t *testing.T) {
	text := fmt.Sprint(ComputerExtensions())
	for _, want := range []string{
		`{"window_change": true}`, `{"region_stable": true}`, "no rect",
		`wait_for with {"title_contains"`, "Contract 1 only: wait", "list_windows", "space screen", "24 screen pixels",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("desktop.use schema is missing %q", want)
		}
	}
	if strings.Contains(text, "; wait uses expect_title;") {
		t.Fatal("desktop.use still presents wait as a general action")
	}
}
