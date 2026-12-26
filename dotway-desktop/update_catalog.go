package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const releaseListURL = "https://api.github.com/repos/trydotway/dotway/releases?per_page=30"
const releasePageURL = "https://github.com/trydotway/dotway/releases"
const storeManagedUpdateMessage = "Updates are managed by Microsoft Store."

type UpdateStatus struct {
	CurrentVersion string `json:"currentVersion"`
	LatestVersion  string `json:"latestVersion"`
	Channel        string `json:"channel"`
	Available      bool   `json:"available"`
	ReleaseURL     string `json:"releaseUrl"`
	CheckedAt      string `json:"checkedAt"`
	Error          string `json:"error"`
}

type githubRelease struct {
	TagName    string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	} `json:"assets"`
}

type releaseVersion struct {
	major, minor, patch, rc int
	stable                  bool
}

var releaseVersionRE = regexp.MustCompile(`^v?([0-9]{1,6})\.([0-9]{1,6})\.([0-9]{1,6})(?:-rc\.([0-9]{1,6}))?$`)

func parseReleaseVersion(s string) (releaseVersion, bool) {
	m := releaseVersionRE.FindStringSubmatch(s)
	if m == nil {
		return releaseVersion{}, false
	}
	a, _ := strconv.Atoi(m[1])
	b, _ := strconv.Atoi(m[2])
	c, _ := strconv.Atoi(m[3])
	r, _ := strconv.Atoi(m[4])
	return releaseVersion{a, b, c, r, m[4] == ""}, true
}

func newerRelease(a, b releaseVersion) bool {
	if a.major != b.major {
		return a.major > b.major
	}
	if a.minor != b.minor {
		return a.minor > b.minor
	}
	if a.patch != b.patch {
		return a.patch > b.patch
	}
	if a.stable != b.stable {
		return a.stable
	}
	return a.rc > b.rc
}

func desktopAssetName(version, osName, arch string) string {
	prefix := "dotway-" + version + "-" + osName + "-" + arch
	switch osName {
	case "windows":
		return prefix + ".msi"
	case "linux":
		return prefix + ".deb"
	case "darwin":
		return prefix + "-app.zip"
	}
	return ""
}

func chooseUpdate(current, channel, osName, arch string, releases []githubRelease) UpdateStatus {
	status := UpdateStatus{CurrentVersion: current, Channel: channel, ReleaseURL: releasePageURL}
	installed, comparable := parseReleaseVersion(current)
	if !comparable {
		status.Error = "Development build: automatic release comparison unavailable."
		return status
	}
	var best releaseVersion
	foundEligible := false
	for _, release := range releases {
		if release.Draft || (channel == "stable" && release.Prerelease) {
			continue
		}
		candidate, ok := parseReleaseVersion(release.TagName)
		if !ok || candidate.stable == release.Prerelease || (foundEligible && !newerRelease(candidate, best)) {
			continue
		}
		version := strings.TrimPrefix(release.TagName, "v")
		want := desktopAssetName(version, osName, arch)
		if want == "" {
			continue
		}
		found := map[string]bool{}
		for _, asset := range release.Assets {
			if asset.Size > 0 {
				found[asset.Name] = true
			}
		}
		// Metadata is discovery only, not a signature verification result.
		// The signed-checksum verification remains mandatory before activation.
		eligible := found[want] || (osName == "windows" && found[strings.TrimSuffix(want, ".msi")+"-setup.exe"])
		if !eligible || !found["SHA256SUMS"] || !found["SHA256SUMS.sigstore.json"] || !found["release-manifest.json"] {
			continue
		}
		best = candidate
		foundEligible = true
		status.Available = newerRelease(candidate, installed)
		status.LatestVersion = version
		status.ReleaseURL = releasePageURL + "/tag/" + release.TagName
	}
	return status
}

func fetchUpdate(ctx context.Context, current, channel string) (UpdateStatus, error) {
	status := UpdateStatus{CurrentVersion: current, Channel: channel}
	if channel != "stable" && channel != "rc" {
		return status, errors.New("invalid update channel")
	}
	if microsoftStoreEdition {
		status.Error = storeManagedUpdateMessage
		return status, nil
	}
	status.ReleaseURL = releasePageURL
	if _, ok := parseReleaseVersion(current); !ok {
		status.Error = "Development build: automatic release comparison unavailable."
		return status, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, releaseListURL, nil)
	if err != nil {
		return status, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "Dotway-Desktop-Update-Discovery")
	client := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return status, errors.New("Could not reach the official release catalog")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return status, fmt.Errorf("Official release catalog returned HTTP %d", resp.StatusCode)
	}
	const maxBody = 4 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || len(raw) > maxBody {
		return status, errors.New("Invalid release catalog response")
	}
	var releases []githubRelease
	if err = json.Unmarshal(raw, &releases); err != nil {
		return status, errors.New("Invalid release catalog response")
	}
	return chooseUpdate(current, channel, runtime.GOOS, runtime.GOARCH, releases), nil
}
