//go:build linux

package browser

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// Mozilla publishes the current version, the archive and its checksum. Tests
// replace the two addresses.
var (
	versionsURL = "https://product-details.mozilla.org/1.0/firefox_versions.json"
	releasesURL = "https://releases.mozilla.org/pub/firefox/releases/"
)

const maxArchive = 400 << 20

var firefoxVersion = regexp.MustCompile(`^[0-9]{2,4}(\.[0-9]{1,3}){1,2}$`)

// CanInstall reports whether Install has a browser for this computer.
func CanInstall() bool { return runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64" }

// Install downloads Firefox into dir, for this user only and without
// administrator rights. Firefox then keeps itself up to date.
func Install(ctx context.Context, dir string, progress func(percent int)) error {
	if Installed(dir) != "" {
		return nil
	}
	platform := map[string]string{"amd64": "linux-x86_64", "arm64": "linux-aarch64"}[runtime.GOARCH]
	if platform == "" {
		return errors.New("there is no Firefox for this processor")
	}
	for _, tool := range []string{"tar", "xz"} {
		if err := executable(tool); err != nil {
			return err
		}
	}
	version, err := latestFirefox(ctx)
	if err != nil {
		return err
	}
	name := platform + "/en-US/firefox-" + version + ".tar.xz"
	checksum, err := firefoxChecksum(ctx, version, name)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	work, err := os.MkdirTemp(dir, ".download-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	archive := filepath.Join(work, "firefox.tar.xz")
	if err = download(ctx, releasesURL+version+"/"+name, archive, checksum, progress); err != nil {
		return err
	}
	if raw, err := exec.CommandContext(ctx, "tar", "-xJf", archive, "-C", work, "--no-same-owner").CombinedOutput(); err != nil {
		return fmt.Errorf("unpack the browser: %w: %s", err, strings.TrimSpace(string(raw)))
	}
	if Installed(work) == "" {
		return errors.New("the downloaded archive holds no browser")
	}
	return os.Rename(filepath.Join(work, "firefox"), filepath.Join(dir, "firefox"))
}

func get(ctx context.Context, address string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		return nil, fmt.Errorf("%s: HTTP %d", request.URL.Host, response.StatusCode)
	}
	return response, nil
}

func latestFirefox(ctx context.Context) (string, error) {
	response, err := get(ctx, versionsURL)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	var versions struct {
		Latest string `json:"LATEST_FIREFOX_VERSION"`
	}
	if err = json.NewDecoder(io.LimitReader(response.Body, 1<<16)).Decode(&versions); err != nil {
		return "", err
	}
	if !firefoxVersion.MatchString(versions.Latest) {
		return "", errors.New("Mozilla named no Firefox version")
	}
	return versions.Latest, nil
}

func firefoxChecksum(ctx context.Context, version, name string) (string, error) {
	response, err := get(ctx, releasesURL+version+"/SHA256SUMS")
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	lines := bufio.NewScanner(io.LimitReader(response.Body, 8<<20))
	for lines.Scan() {
		if sum, file, ok := strings.Cut(lines.Text(), "  "); ok && file == name && len(sum) == 64 {
			return strings.ToLower(sum), nil
		}
	}
	return "", errors.New("Mozilla published no checksum for Firefox " + version)
}

func download(ctx context.Context, address, target, checksum string, progress func(int)) error {
	response, err := get(ctx, address)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	hash := sha256.New()
	counter := &counting{total: response.ContentLength, report: progress, last: -1}
	size, err := io.Copy(io.MultiWriter(out, hash, counter), io.LimitReader(response.Body, maxArchive+1))
	if err != nil {
		return err
	}
	if size > maxArchive || hex.EncodeToString(hash.Sum(nil)) != checksum {
		return errors.New("the downloaded browser does not match its checksum")
	}
	return out.Close()
}

type counting struct {
	done, total int64
	last        int
	report      func(int)
}

func (c *counting) Write(p []byte) (int, error) {
	c.done += int64(len(p))
	if c.report != nil && c.total > 0 {
		if percent := int(c.done * 100 / c.total); percent != c.last {
			c.last = percent
			c.report(percent)
		}
	}
	return len(p), nil
}
