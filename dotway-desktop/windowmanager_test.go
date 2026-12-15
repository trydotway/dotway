package main

import "testing"

func TestWindowWidthForView(t *testing.T) {
	cases := []struct {
		mode ViewMode
		want int
	}{
		{ViewModeDefault, defaultWindowWidth},
		{ViewModeAdvanced, advancedWindowWidth},
		{ViewMode("unknown"), defaultWindowWidth},
	}
	for _, tc := range cases {
		if got := windowWidthForView(tc.mode); got != tc.want {
			t.Fatalf("windowWidthForView(%q)=%d want %d", tc.mode, got, tc.want)
		}
	}
}
