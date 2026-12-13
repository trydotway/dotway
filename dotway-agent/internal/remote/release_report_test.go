package remote

import (
	"encoding/json"
	"strings"
	"testing"

	"dotway.dev/agent/internal/release"
)

func TestReleaseReportKeepsBuildDataOutOfVersions(t *testing.T) {
	desktop := release.Build{Version: "2.0.0-rc.1", Number: "1490", Revision: strings.Repeat("a", 40), BuiltAt: "2026-12-12T00:24:35+07:00"}
	report := BuildReleaseReport("1490", strings.Repeat("a", 40), "2026-12-12T00:24:35+07:00",
		release.Installed{Package: desktop, Channel: release.ChannelRC, Desktop: &desktop})
	if report.DesktopVersion != "2.0.0-rc.1" || report.BuildInfo["desktop_build"] != "1490" ||
		report.BuildInfo["core_build"] != "1490" || report.BuildInfo["package_build"] != "1490" ||
		report.BuildInfo["package_revision"] != strings.Repeat("a", 40) ||
		report.BuildInfo["package_built_at"] != "2026-12-12T00:24:35+07:00" {
		t.Fatalf("report = %+v", report)
	}
	frame, err := json.Marshal(Frame{Type: "heartbeat", AgentVersion: "2.0.0-rc.1", DesktopVersion: report.DesktopVersion, BuildInfo: report.BuildInfo})
	if err != nil || !strings.Contains(string(frame), `"desktop_version":"2.0.0-rc.1"`) || !strings.Contains(string(frame), `"build_info":{`) {
		t.Fatalf("heartbeat frame = %s / %v", frame, err)
	}

	// A replaced or missing Desktop is not reported; a development GoCore
	// without metadata sends no build_info at all.
	unverified := BuildReleaseReport("", "", "", release.Installed{Package: desktop, Channel: release.ChannelRC})
	if unverified.DesktopVersion != "" || unverified.BuildInfo["desktop_build"] != "" ||
		unverified.BuildInfo["package_build"] != "1490" || unverified.BuildInfo["package_revision"] != strings.Repeat("a", 40) {
		t.Fatalf("unverified Desktop report lost package truth or guessed Desktop: %+v", unverified)
	}
	if empty := BuildReleaseReport("", "", "", release.Installed{}); empty.BuildInfo != nil || empty.DesktopVersion != "" {
		t.Fatalf("development report = %+v", empty)
	}
	raw, _ := json.Marshal(Frame{Type: "heartbeat", AgentVersion: "2.0.0-dev"})
	if strings.Contains(string(raw), "desktop_version") || strings.Contains(string(raw), "build_info") {
		t.Fatalf("older-compatible heartbeat carries empty release fields: %s", raw)
	}
}
