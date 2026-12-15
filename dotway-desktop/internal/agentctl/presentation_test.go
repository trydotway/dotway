package agentctl

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestShareSafePresentation(t *testing.T) {
	var d Diagnostics
	if err := json.Unmarshal([]byte(`{"version":"0.2.0-dev","config":{"state":"attention","schema_version":1,"path":"SYNTHETIC_PATH","findings":[{"detail":"SYNTHETIC_SECRET"}]},"attention":["SYNTHETIC_SECRET"],"device_id":"SYNTHETIC_ID"}`), &d); err != nil {
		t.Fatal(err)
	}
	got := d.Summary() + d.SettingsSummary()
	for _, want := range []string{"0.2.0-dev", "Needs attention", "Schema version: 1", "Policy findings: 1", "requiring attention: 1"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	if strings.Contains(got, "SYNTHETIC") {
		t.Fatalf("private data escaped projection: %s", got)
	}
	d.Version = "0.2.0\nSYNTHETIC"
	if got := d.ProductVersion(); got != "Unavailable" {
		t.Fatalf("unexpected version presentation %q", got)
	}
}

func TestActivityPresentation(t *testing.T) {
	header := `{"type":"dotway-activity-export","schema":2,"records":2}` + "\n"
	rows := `{"at":"2026-12-03T12:00:00Z","event":"tool.call","outcome":"denied","fields":{"tool":"screen.capture","path":"SYNTHETIC_SECRET"}}` + "\n" +
		`{"at":"2026-12-03T12:01:00Z","event":"SYNTHETIC_SECRET","outcome":"SYNTHETIC_SECRET"}` + "\n"
	got, err := activitySummary([]byte(header + rows))
	if err != nil || !strings.Contains(got, "Screen access   Denied") || !strings.Contains(got, "12:01   Activity   Recorded") ||
		strings.Contains(got, "SYNTHETIC") || strings.Contains(got, "screen.capture") {
		t.Fatalf("summary %q, %v", got, err)
	}
	for _, input := range []string{header, header + rows + rows, strings.Replace(header+rows, `"schema":2`, `"schema":3`, 1)} {
		if _, err := activitySummary([]byte(input)); err == nil {
			t.Error("accepted incomplete or incompatible activity output")
		}
	}
}

func TestActivityPresentationDeduplicatesAdjacentEvents(t *testing.T) {
	header := `{"type":"dotway-activity-export","schema":2,"records":3}` + "\n"
	rows := `{"at":"2026-12-07T02:53:00Z","event":"agent.lifecycle","outcome":"success"}` + "\n" +
		`{"at":"2026-12-07T02:54:00Z","event":"agent.lifecycle","outcome":"success"}` + "\n" +
		`{"at":"2026-12-07T02:55:00Z","event":"agent.lifecycle","outcome":"success"}` + "\n"
	got, err := activitySummary([]byte(header + rows))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(got, "Core lifecycle") != 1 || !strings.Contains(got, "Completed (3 events)") {
		t.Fatalf("expected one collapsed lifecycle entry, got %q", got)
	}
}

func TestPrivacySummaryDoesNotAssertSharingOff(t *testing.T) {
	for _, status := range []Status{{}, {Service: ServiceStatus{Manager: "windows-service", Installed: true}}} {
		got := status.PrivacySummary()
		if !strings.Contains(got, "Stop background Agent") || !strings.Contains(got, "OS permission") || strings.Contains(got, "sharing is off") {
			t.Fatalf("misleading privacy status: %q", got)
		}
	}
}
