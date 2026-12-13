package remote

import (
	"testing"

	"dotway.dev/agent/internal/buildinfo"
)

// Version policy: when a release build stamps buildinfo.Version, the remote
// runtime metadata fallback must follow it. Field names, header names and the
// "dotway-go-<version>" format are unchanged.
func TestRuntimeMetadataFallbackFollowsBuildIdentity(t *testing.T) {
	saved := buildinfo.Version
	buildinfo.Version = "9.9.9-policy-test"
	defer func() { buildinfo.Version = saved }()
	cfg, err := normalizeConfig(Config{ServerURL: "https://gateway.example.invalid", StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AgentVersion != "9.9.9-policy-test" || cfg.RuntimeVersion != "dotway-go-9.9.9-policy-test" {
		t.Fatalf("fallback metadata %q/%q does not follow the stamped build identity", cfg.AgentVersion, cfg.RuntimeVersion)
	}
	explicit, err := normalizeConfig(Config{ServerURL: "https://gateway.example.invalid", StateDir: t.TempDir(), AgentVersion: "caller", RuntimeVersion: "caller-runtime"})
	if err != nil || explicit.AgentVersion != "caller" || explicit.RuntimeVersion != "caller-runtime" {
		t.Fatalf("explicit caller metadata was overridden: %+v err=%v", explicit, err)
	}
}
