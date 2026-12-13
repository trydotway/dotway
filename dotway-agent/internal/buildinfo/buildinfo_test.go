package buildinfo

import (
	"regexp"
	"strings"
	"testing"

	"dotway.dev/agent/internal/release"
)

func TestDefaultVersionComesFromCanonicalReleaseLine(t *testing.T) {
	if Version != release.DevelopmentVersion {
		t.Fatalf("default version = %q, want %q", Version, release.DevelopmentVersion)
	}
	if Agent() != "dotway-agent "+release.DevelopmentVersion {
		t.Fatalf("agent identity = %q", Agent())
	}
}

func TestDetailsKeepsBuildMetadataSeparateFromVersion(t *testing.T) {
	savedNumber, savedRevision, savedBuiltAt := BuildNumber, Revision, BuiltAt
	t.Cleanup(func() {
		BuildNumber, Revision, BuiltAt = savedNumber, savedRevision, savedBuiltAt
	})
	BuildNumber = "1490"
	Revision = strings.Repeat("a", 40)
	BuiltAt = "2026-12-12T00:24:35Z"
	got := Details()
	if got != "build 1490 · aaaaaaaaaaaa · 2026-12-12T00:24:35Z" {
		t.Fatalf("details = %q", got)
	}
	if strings.Contains(Agent(), BuildNumber) || strings.Contains(Agent(), BuiltAt) {
		t.Fatalf("agent version leaked build metadata: %q", Agent())
	}
}

func TestVersionFollowsPolicy(t *testing.T) {
	semver := regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
	if !semver.MatchString(Version) {
		t.Fatalf("version %q is not SemVer", Version)
	}
	if n := len("dotway-go-" + Version); n > 64 {
		t.Fatalf("runtime metadata length %d exceeds the 64-character gateway bound", n)
	}
}

func TestAgentIdentityIsSingleSource(t *testing.T) {
	if strings.TrimSpace(Version) == "" || strings.ContainsAny(Version, " \t\r\n") {
		t.Fatalf("invalid version %q", Version)
	}
	if got, want := Agent(), Component+" "+Version; got != want {
		t.Fatalf("Agent() = %q, want %q", got, want)
	}
	if Product != "Dotway" || Component != "dotway-agent" {
		t.Fatalf("unexpected product identity %q/%q", Product, Component)
	}
}
