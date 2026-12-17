package main

import (
	"encoding/json"
	"fmt"
	"testing"
)

func fixtureRelease(tag string, prerelease bool, osName, arch string) githubRelease {
	version := tag[1:]
	raw := fmt.Sprintf(`{"tag_name":%q,"prerelease":%t,"assets":[{"name":%q,"size":1},{"name":"SHA256SUMS","size":1},{"name":"SHA256SUMS.sigstore.json","size":1},{"name":"release-manifest.json","size":1}]}`, tag, prerelease, desktopAssetName(version, osName, arch))
	var r githubRelease
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		panic(err)
	}
	return r
}
func TestChooseUpdate(t *testing.T) {
	rc6 := fixtureRelease("v2.0.0-rc.6", true, "windows", "amd64")
	rc7 := fixtureRelease("v2.0.0-rc.7", true, "windows", "amd64")
	rc10 := fixtureRelease("v2.0.0-rc.10", true, "windows", "amd64")
	stable := fixtureRelease("v2.0.0", false, "windows", "amd64")
	draft := fixtureRelease("v2.1.0", false, "windows", "amd64")
	draft.Draft = true
	incomplete := fixtureRelease("v3.0.0", false, "windows", "amd64")
	incomplete.Assets = incomplete.Assets[:1]
	wrongArch := fixtureRelease("v4.0.0", false, "darwin", "arm64")
	releases := []githubRelease{rc10, rc6, rc7, stable, draft, incomplete, wrongArch}
	for _, tc := range []struct {
		name, current, channel, want string
		available                    bool
		releases                     []githubRelease
	}{
		{"rc numeric", "2.0.0-rc.6", "rc", "2.0.0-rc.10", true, []githubRelease{rc7, rc10, rc6}},
		{"stable only", "2.0.0-rc.6", "stable", "2.0.0", true, releases},
		{"stable supersedes rc", "2.0.0-rc.10", "rc", "2.0.0", true, releases},
		{"same version", "2.0.0", "stable", "2.0.0", false, releases},
		{"no downgrade", "2.0.1", "stable", "2.0.0", false, releases},
		{"rc not offered stable", "2.0.0-rc.6", "stable", "", false, []githubRelease{rc7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := chooseUpdate(tc.current, tc.channel, "windows", "amd64", tc.releases)
			if got.Available != tc.available || got.LatestVersion != tc.want {
				t.Fatalf("got %+v", got)
			}
		})
	}
}
func TestAssetNames(t *testing.T) {
	for _, tc := range []struct{ os, arch, want string }{{"windows", "amd64", "dotway-2.0.0-rc.6-windows-amd64.msi"}, {"linux", "amd64", "dotway-2.0.0-rc.6-linux-amd64.deb"}, {"darwin", "amd64", "dotway-2.0.0-rc.6-darwin-amd64-app.zip"}, {"darwin", "arm64", "dotway-2.0.0-rc.6-darwin-arm64-app.zip"}} {
		if got := desktopAssetName("2.0.0-rc.6", tc.os, tc.arch); got != tc.want {
			t.Errorf("got %s want %s", got, tc.want)
		}
	}
}
func TestRejectUnsafeVersion(t *testing.T) {
	for _, v := range []string{"v2.0.0/../../foo", "v2.0.0-rc.x", "dev", "v2.0.0?x=y"} {
		if _, ok := parseReleaseVersion(v); ok {
			t.Errorf("accepted %q", v)
		}
	}
}

func TestLegacyWindowsDiscovery(t *testing.T) {
	release := fixtureRelease("v2.0.0-rc.7", true, "windows", "amd64")
	release.Assets[0].Name = "dotway-2.0.0-rc.7-windows-amd64-setup.exe"
	if !chooseUpdate("2.0.0-rc.6", "rc", "windows", "amd64", []githubRelease{release}).Available {
		t.Fatal("lost EXE compatibility")
	}
	release.Assets[0].Name = "dotway-2.0.0-rc.7-windows-amd64.msi"
	release.Assets = release.Assets[:2]
	if chooseUpdate("2.0.0-rc.6", "rc", "windows", "amd64", []githubRelease{release}).Available {
		t.Fatal("accepted incomplete integrity metadata")
	}
}
