//go:build windows

package service

import (
	"testing"
	"time"
)

func TestGuardKnowsWhatWasOnPurpose(t *testing.T) {
	const pid = 4711
	for name, test := range map[string]struct {
		ending agentEnding
		want   bool
	}{
		"a clean end":                       {agentEnding{exitCode: 0, noted: pid}, true},
		"signed out, no note":               {agentEnding{exitCode: 0}, true},
		"a crash":                           {agentEnding{exitCode: 2, noted: pid}, false},
		"a crash, the App cleaned the note": {agentEnding{exitCode: 0xC0000005}, false},
		"ended by another program":          {agentEnding{exitCode: 1, noted: pid}, false},
		"stopped by an older command":       {agentEnding{exitCode: 1}, true},
		"an error the Agent reported":       {agentEnding{exitCode: 1, failed: true}, false},
		"another Agent runs":                {agentEnding{exitCode: 2, noted: pid + 1}, true},
	} {
		if got := test.ending.onPurpose(pid); got != test.want {
			t.Errorf("%s: on purpose = %v", name, got)
		}
	}
}

func TestGuardRestsLongerEachTime(t *testing.T) {
	last := time.Duration(-1)
	for crashes := range 5 {
		if d := guardDelay(crashes); d <= last || d > time.Minute {
			t.Errorf("after %d crashes: %v", crashes, d)
		} else {
			last = d
		}
	}
	if guardDelay(1000) != time.Minute || guardDelay(-1) != 0 {
		t.Error("out of the table")
	}
}
