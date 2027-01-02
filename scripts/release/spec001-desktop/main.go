// Build versioned Spec001 Desktop packages from an exact committed canonical release revision.
package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"embed"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"io/fs"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type artifact struct {
	Name       string `json:"name"`
	Platform   string `json:"platform"`
	Arch       string `json:"arch"`
	Type       string `json:"type"`
	Bytes      int64  `json:"bytes"`
	SHA256     string `json:"sha256"`
	Signing    string `json:"signing"`
	Acceptance string `json:"acceptance"`
}

type manifest struct {
	Schema              int           `json:"schema"`
	Product             string        `json:"product"`
	Version             string        `json:"version"`
	BuildNumber         uint64        `json:"build_number,omitempty"`
	Revision            string        `json:"revision"`
	Channel             string        `json:"channel"`
	GatewayOrigin       string        `json:"gateway_origin,omitempty"`
	PortalOrigin        string        `json:"portal_origin,omitempty"`
	BuiltAt             string        `json:"built_at"`
	ThirdPartyNotices   string        `json:"third_party_notices"`
	ThirdPartyNoticeSHA string        `json:"third_party_notices_sha256"`
	CoreNotices         payloadFile   `json:"core_notices"`
	SBOMs               []payloadFile `json:"sboms"`
	Payloads            []payloadFile `json:"payloads,omitempty"`
	Toolchain           string        `json:"go_toolchain"`
	Artifacts           []artifact    `json:"artifacts"`
}

type payloadFile struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type payloadManifest struct {
	Schema      int           `json:"schema"`
	Version     string        `json:"version"`
	BuildNumber uint64        `json:"build_number,omitempty"`
	Revision    string        `json:"revision"`
	Channel     string        `json:"channel,omitempty"`
	BuiltAt     string        `json:"built_at,omitempty"`
	Files       []payloadFile `json:"files"`
}

type headlessManifest struct {
	Schema      int           `json:"schema"`
	Product     string        `json:"product"`
	Edition     string        `json:"edition"`
	Version     string        `json:"version"`
	BuildNumber uint64        `json:"build_number,omitempty"`
	Revision    string        `json:"revision"`
	Channel     string        `json:"channel"`
	BuiltAt     string        `json:"built_at"`
	Platform    string        `json:"platform"`
	Arch        string        `json:"arch"`
	Files       []payloadFile `json:"files"`
}

type canonicalReleaseSource struct {
	Schema     int      `json:"schema"`
	Product    string   `json:"product"`
	Components []string `json:"components"`
	Stable     string   `json:"stable"`
	RC         string   `json:"rc"`
}

type releaseIdentity struct {
	Version     string
	BuildNumber uint64
	Revision    string
	Channel     string
	BuiltAt     string
}

//go:embed windows_installer.tmpl
var installerTemplate embed.FS

const (
	whiteIcon         = "assets/brand/dotway-logo-white.png"
	colourIcon        = "assets/brand/dotway-logo.png"
	thirdPartyNotices = "third_party/THIRD_PARTY_NOTICES.txt"
	coreNotices       = "third_party/CORE_THIRD_PARTY_NOTICES.txt"
	sbomTool          = "scripts/release/spec001-sbom/main.go"
	macSealTool       = "scripts/release/spec001-desktop/macos-seal/main.go"
	releaseSourcePath = "release/dotway-release.json"
	linuxAgentImage   = "scripts/release/spec001-desktop/linux-agent.Dockerfile"
)

var versionRE = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

func main() {
	revision := flag.String("revision", "", "exact committed Dotway source SHA")
	version := flag.String("version", "", "canonical Stable or RC release version from release/dotway-release.json")
	out := flag.String("out", "", "existing absolute parent directory")
	targets := flag.String("targets", "windows-amd64,darwin-amd64,darwin-arm64", "comma-separated OS-architecture pairs")
	edition := flag.String("edition", "desktop", "artifact edition: desktop, headless, or all")
	gateway := flag.String("gateway-origin", "", "packaged HTTPS Gateway origin (paired with --portal-origin)")
	portal := flag.String("portal-origin", "", "packaged HTTPS Portal origin (paired with --gateway-origin)")
	flag.Parse()
	if err := buildWithOriginsAndEdition(*revision, *version, *out, *targets, *gateway, *portal, *edition); err != nil {
		log.Fatal(err)
	}
}

func build(revision, version, out, requestedTargets string) error {
	return buildWithOriginsAndEdition(revision, version, out, requestedTargets, "", "", "desktop")
}

func buildWithOrigins(revision, version, out, requestedTargets, gateway, portal string) error {
	return buildWithOriginsAndEdition(revision, version, out, requestedTargets, gateway, portal, "desktop")
}

func buildWithOriginsAndEdition(revision, version, out, requestedTargets, gateway, portal, edition string) error {
	gateway, portal, err := releaseOrigins(gateway, portal)
	if err != nil {
		return err
	}
	if decoded, err := hex.DecodeString(revision); err != nil || len(decoded) != 20 || strings.ToLower(revision) != revision {
		return errors.New("revision must be a full lowercase Git commit SHA")
	}
	if !validVersion(version) {
		return errors.New("version must be a product SemVer of at most 54 characters")
	}
	targets, err := parseTargets(requestedTargets)
	if err != nil {
		return err
	}
	buildDesktop, buildHeadless, err := parseEdition(edition)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(out) {
		return errors.New("out must be an absolute directory")
	}
	if info, err := os.Stat(out); err != nil || !info.IsDir() {
		return errors.New("out must already exist")
	}
	resolved, err := exec.Command("git", "rev-parse", "--verify", revision+"^{commit}").Output()
	if err != nil || strings.TrimSpace(string(resolved)) != revision {
		return errors.New("revision does not resolve to the requested commit")
	}
	if err := exec.Command("git", "diff", "--quiet", revision, "--", "scripts/release/spec001-desktop").Run(); err != nil {
		return errors.New("desktop package builder must match the requested source revision")
	}
	channel, err := canonicalReleaseAtRevision(revision, version)
	if err != nil {
		return err
	}
	builtAt, err := revisionBuiltAt(revision)
	if err != nil {
		return err
	}
	buildNumber, err := revisionBuildNumber(revision)
	if err != nil {
		return err
	}
	identity := releaseIdentity{Version: version, BuildNumber: buildNumber, Revision: revision, Channel: channel, BuiltAt: builtAt}
	if buildDesktop {
		if object, err := exec.Command("git", "cat-file", "-t", revision+":"+whiteIcon).Output(); err != nil || strings.TrimSpace(string(object)) != "blob" {
			return fmt.Errorf("required white desktop icon %s is missing at %s", whiteIcon, revision)
		}
		if object, err := exec.Command("git", "cat-file", "-t", revision+":"+colourIcon).Output(); err != nil || strings.TrimSpace(string(object)) != "blob" {
			return fmt.Errorf("required colour icon %s is missing at %s", colourIcon, revision)
		}
	}
	if object, err := exec.Command("git", "cat-file", "-t", revision+":"+thirdPartyNotices).Output(); err != nil || strings.TrimSpace(string(object)) != "blob" {
		return fmt.Errorf("required third-party notice %s is missing at %s", thirdPartyNotices, revision)
	}
	dest := filepath.Join(out, version+"-"+revision[:12])
	if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("destination already exists or is inaccessible: %s", dest)
	}

	work, err := os.MkdirTemp(out, ".dotway-desktop-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	sourceZip := filepath.Join(work, "source.zip")
	archivePaths := []string{"dotway-agent", "release", thirdPartyNotices, coreNotices, sbomTool}
	if buildDesktop {
		archivePaths = append(archivePaths, "dotway-desktop", whiteIcon, colourIcon, macSealTool, linuxAgentImage)
	}
	gitArgs := append([]string{"archive", "--format=zip", "-o", sourceZip, revision}, archivePaths...)
	git := exec.Command("git", gitArgs...)
	git.Stderr = os.Stderr
	if err := git.Run(); err != nil {
		return fmt.Errorf("archive source: %w", err)
	}
	source := filepath.Join(work, "source")
	if err := unzip(sourceZip, source); err != nil {
		return err
	}
	if buildDesktop {
		if err := stageReleaseOrigins(source, gateway, portal); err != nil {
			return err
		}
	} else if gateway != "" || portal != "" {
		return errors.New("packaged gateway/portal origins currently require the desktop or all edition; headless enrollment uses the explicit CLI server")
	}
	if buildDesktop {
		if _, err = stageDesktopIcon(source); err != nil {
			return err
		}
	}
	stage := filepath.Join(work, "release")
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return err
	}
	noticePath := filepath.Join(source, filepath.FromSlash(thirdPartyNotices))
	noticeItem, err := fileDigest(noticePath)
	if err != nil {
		return fmt.Errorf("digest third-party notices: %w", err)
	}
	if noticeItem.Name != "THIRD_PARTY_NOTICES.txt" {
		return errors.New("unexpected third-party notice filename")
	}
	if err := copyFile(noticePath, filepath.Join(stage, noticeItem.Name), 0o400); err != nil {
		return err
	}

	corePath := filepath.Join(source, coreNotices)
	coreItem, err := fileDigest(corePath)
	if err != nil {
		return err
	}
	if err := copyFile(corePath, filepath.Join(stage, coreItem.Name), 0o400); err != nil {
		return err
	}
	goEnv := exec.Command("go", "env", "GOVERSION", "GOMODCACHE")
	goEnv.Dir = filepath.Join(source, "dotway-agent")
	envRaw, err := goEnv.Output()
	if err != nil {
		return fmt.Errorf("read Dotway Go environment: %w", err)
	}
	toolchain, cache, ok := strings.Cut(strings.TrimSpace(string(envRaw)), "\n")
	if !ok || !filepath.IsAbs(cache) {
		return errors.New("unexpected Go build environment")
	}
	release := manifest{
		Schema: 2, Product: "dotway", Version: identity.Version, BuildNumber: identity.BuildNumber, Revision: identity.Revision,
		Channel: identity.Channel, BuiltAt: identity.BuiltAt, Toolchain: toolchain,
		GatewayOrigin: gateway, PortalOrigin: portal,
		ThirdPartyNotices: noticeItem.Name, ThirdPartyNoticeSHA: noticeItem.SHA256, CoreNotices: coreItem,
	}
	for _, target := range targets {
		platform, arch, _ := strings.Cut(target, "-")
		var binaries []string
		if buildHeadless {
			item, binary, buildErr := buildHeadlessArtifact(source, work, stage, identity, platform, arch, noticePath, corePath)
			if buildErr != nil {
				return buildErr
			}
			release.Artifacts = append(release.Artifacts, item)
			binaries = append(binaries, binary)
		}
		if buildDesktop {
			var item artifact
			switch platform {
			case "windows":
				payload, buildErr := buildWindows(source, work, stage, identity, noticePath, corePath)
				if buildErr != nil {
					return buildErr
				}
				release.Payloads = append(release.Payloads, payload)
				bin := filepath.Join(work, "windows-payload")
				binaries = append(binaries, filepath.Join(bin, "dotway-agent.exe"), filepath.Join(bin, "dotway.exe"))
			case "darwin":
				item, err = buildMac(source, work, stage, identity, arch, noticePath, corePath)
				bundle := filepath.Join(work, "mac-"+arch, "dotway.app")
				binaries = append(binaries, filepath.Join(bundle, macAgentProgram), filepath.Join(bundle, "Contents", "MacOS", "dotway"))
			case "linux":
				item, err = buildLinux(source, work, stage, identity, arch)
				bin := filepath.Join(work, "linux-"+arch, "usr", "lib", "dotway")
				binaries = append(binaries, filepath.Join(bin, "dotway-agent"), filepath.Join(bin, "dotway"))
			}
			if err != nil {
				return err
			}
			if platform != "windows" { // The Windows worker binds the verified payload into the final MSI.
				release.Artifacts = append(release.Artifacts, item)
			}
		}
		inventory, err := writeSBOM(source, stage, target, revision, builtAt, cache, binaries, buildDesktop, buildHeadless)
		if err != nil {
			return err
		}
		release.SBOMs = append(release.SBOMs, inventory)
	}
	sort.Slice(release.Artifacts, func(i, j int) bool { return release.Artifacts[i].Name < release.Artifacts[j].Name })
	raw, err := json.MarshalIndent(release, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(stage, "manifest.json"), append(raw, '\n'), 0o400); err != nil {
		return err
	}
	var sums strings.Builder
	for _, item := range release.Artifacts {
		fmt.Fprintf(&sums, "%s  %s\n", item.SHA256, item.Name)
	}
	for _, input := range release.Payloads {
		fmt.Fprintf(&sums, "%s  %s\n", input.SHA256, input.Name)
	}
	for _, input := range append(release.SBOMs, noticeItem, coreItem) {
		fmt.Fprintf(&sums, "%s  %s\n", input.SHA256, input.Name)
	}
	if err := os.WriteFile(filepath.Join(stage, "SHA256SUMS"), []byte(sums.String()), 0o400); err != nil {
		return err
	}
	if err := os.Rename(stage, dest); err != nil {
		return err
	}
	fmt.Println(dest)
	return nil
}

func canonicalReleaseAtRevision(revision, requested string) (string, error) {
	raw, err := exec.Command("git", "show", revision+":"+releaseSourcePath).Output()
	if err != nil {
		return "", fmt.Errorf("canonical release source %s is missing at %s", releaseSourcePath, revision)
	}
	return canonicalReleaseChannel(raw, requested)
}

func canonicalReleaseChannel(raw []byte, requested string) (string, error) {
	var source canonicalReleaseSource
	if json.Unmarshal(raw, &source) != nil || source.Schema != 1 || source.Product != "Dotway" {
		return "", errors.New("invalid canonical Dotway release source")
	}
	components := map[string]bool{}
	for _, component := range source.Components {
		components[component] = true
	}
	if !components["dotway-agent"] || !components["dotway-desktop"] || !validVersion(source.Stable) ||
		!validVersion(source.RC) || strings.Contains(source.Stable, "-") || !strings.HasPrefix(source.RC, source.Stable+"-rc.") {
		return "", errors.New("canonical Dotway release source does not define one Desktop/GoCore stable and RC line")
	}
	rcNumber := strings.TrimPrefix(source.RC, source.Stable+"-rc.")
	if n, err := strconv.ParseUint(rcNumber, 10, 32); err != nil || n == 0 || strconv.FormatUint(n, 10) != rcNumber {
		return "", errors.New("canonical Dotway RC must use <stable>-rc.N with N >= 1")
	}
	switch requested {
	case source.Stable:
		return "stable", nil
	case source.RC:
		return "rc", nil
	default:
		return "", fmt.Errorf("requested version %q is not the canonical stable or RC version", requested)
	}
}

func revisionBuiltAt(revision string) (string, error) {
	raw, err := exec.Command("git", "show", "-s", "--format=%ct", revision).Output()
	if err != nil {
		return "", errors.New("cannot read revision timestamp")
	}
	seconds, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || seconds < 0 {
		return "", errors.New("invalid revision timestamp")
	}
	return time.Unix(seconds, 0).UTC().Format(time.RFC3339), nil
}

func revisionBuildNumber(revision string) (uint64, error) {
	raw, err := exec.Command("git", "rev-list", "--count", revision).Output()
	if err != nil {
		return 0, errors.New("cannot read revision build number")
	}
	number, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || number == 0 {
		return 0, errors.New("invalid revision build number")
	}
	return number, nil
}

func headlessReadme(identity releaseIdentity, platform string) string {
	lines := []string{
		"Dotway Headless " + identity.Version,
		"",
		"This native Go package contains the Dotway Core/CLI only. It has no Wails, WebView, Electron or Node.js runtime dependency.",
		"Run `./dotway --help` (or `dotway.exe --help` on Windows) for status, enrollment, service, diagnostics and configuration commands.",
		"Headless enrollment uses an explicit approved Gateway/server argument or the existing same-device profile; this archive never embeds credentials.",
		"Service registration follows the current platform CLI contract and must be accepted on the target OS before release promotion.",
	}
	if platform == "linux" {
		lines = append(lines,
			"Linux unattended servers use the system scope. Create an absolute mode-0700 state directory owned by the existing non-root service account, then run the reviewed install command as root:",
			"  ./dotway service install --scope system --run-as-user USER --state-dir /absolute/state/path --server GATEWAY_URL",
			"Start it with `./dotway service start --scope system`; stop disables it until an explicit system-scope start. The default user scope remains available for logged-in desktop sessions.",
		)
	}
	lines = append(lines, "Source revision: "+identity.Revision, "")
	return strings.Join(lines, "\n")
}

func buildHeadlessArtifact(source, work, stage string, identity releaseIdentity, platform, arch, noticePath, corePath string) (artifact, string, error) {
	root := filepath.Join(work, "headless-"+platform+"-"+arch)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return artifact{}, "", err
	}
	binaryName := "dotway"
	if platform == "windows" {
		binaryName += ".exe"
	}
	binary := filepath.Join(root, binaryName)
	if err := goBuild(filepath.Join(source, "dotway-agent"), "./cmd/dotway-agent", binary, platform, arch, agentReleaseLDFlags(identity)); err != nil {
		return artifact{}, "", err
	}
	for _, sourcePath := range []string{noticePath, corePath} {
		if err := copyFile(sourcePath, filepath.Join(root, filepath.Base(sourcePath)), 0o444); err != nil {
			return artifact{}, "", err
		}
	}
	readme := headlessReadme(identity, platform)
	readmePath := filepath.Join(root, "README.txt")
	if err := os.WriteFile(readmePath, []byte(readme), 0o444); err != nil {
		return artifact{}, "", err
	}

	files := make([]payloadFile, 0, 4)
	for _, file := range []string{binary, filepath.Join(root, filepath.Base(noticePath)), filepath.Join(root, filepath.Base(corePath)), readmePath} {
		item, err := fileDigest(file)
		if err != nil {
			return artifact{}, "", err
		}
		files = append(files, item)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	headless := headlessManifest{
		Schema: 1, Product: "dotway", Edition: "headless", Version: identity.Version, BuildNumber: identity.BuildNumber,
		Revision: identity.Revision, Channel: identity.Channel, BuiltAt: identity.BuiltAt, Platform: platform, Arch: arch, Files: files,
	}
	raw, err := json.MarshalIndent(headless, "", "  ")
	if err != nil {
		return artifact{}, "", err
	}
	manifestPath := filepath.Join(root, "headless.json")
	if err := os.WriteFile(manifestPath, append(raw, '\n'), 0o444); err != nil {
		return artifact{}, "", err
	}

	name := fmt.Sprintf("dotway-%s-%s-%s-headless.zip", identity.Version, platform, arch)
	target := filepath.Join(stage, name)
	if err := writeHeadlessArchive(target, root, binaryName); err != nil {
		return artifact{}, "", err
	}
	item, err := describe(target, platform, arch, "headless-zip", artifactSigning(identity), "manual-native-acceptance-pending")
	return item, binary, err
}

func writeHeadlessArchive(target, root, binaryName string) error {
	names := []string{binaryName, "CORE_THIRD_PARTY_NOTICES.txt", "THIRD_PARTY_NOTICES.txt", "README.txt", "headless.json"}
	sort.Strings(names)
	dst, err := os.Create(target)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(dst)
	for _, name := range names {
		if !filepath.IsLocal(name) || filepath.Base(name) != name {
			_ = zw.Close()
			_ = dst.Close()
			return fmt.Errorf("unsafe headless archive entry %q", name)
		}
		mode := fs.FileMode(0o444)
		if name == binaryName {
			mode = 0o755
		}
		if err := zipFile(zw, filepath.Join(root, name), filepath.ToSlash(filepath.Join("dotway-headless", name)), mode); err != nil {
			_ = zw.Close()
			_ = dst.Close()
			return err
		}
	}
	return errors.Join(zw.Close(), dst.Close())
}

func buildWindows(source, work, stage string, identity releaseIdentity, noticePath, corePath string) (payloadFile, error) {
	payloadDir := filepath.Join(work, "windows-payload")
	if err := os.MkdirAll(payloadDir, 0o700); err != nil {
		return payloadFile{}, err
	}
	agent := filepath.Join(payloadDir, "dotway-agent.exe")
	desktop := filepath.Join(payloadDir, "dotway.exe")
	if err := goBuild(filepath.Join(source, "dotway-agent"), "./cmd/dotway-agent", agent, "windows", "amd64", agentReleaseLDFlags(identity)); err != nil {
		return payloadFile{}, err
	}
	// Stamp the resource in the isolated export, never the source checkout.
	info := filepath.Join(source, "dotway-desktop", "build", "windows", "info.json")
	raw, err := os.ReadFile(info)
	if err != nil {
		return payloadFile{}, err
	}
	var metadata map[string]map[string]any
	if err = json.Unmarshal(raw, &metadata); err != nil {
		return payloadFile{}, err
	}
	props, ok := metadata["info"]["0409"].(map[string]any)
	if !ok || metadata["fixed"] == nil {
		return payloadFile{}, errors.New("invalid Windows resource metadata")
	}
	props["ProductVersion"] = identity.Version
	base, rc, preview := strings.Cut(identity.Version, "-rc.")
	build := "65535"
	if preview {
		build = rc
		metadata["fixed"]["flags"] = "Prerelease"
	}
	numeric := base + "." + build
	props["FileVersion"] = numeric
	props["OriginalFilename"] = "dotway.exe"
	metadata["fixed"]["file_version"] = numeric
	metadata["fixed"]["product_version"] = numeric
	raw, err = json.Marshal(metadata)
	if err != nil {
		return payloadFile{}, err
	}
	if err = os.WriteFile(info, raw, 0600); err != nil {
		return payloadFile{}, err
	}
	if err := wailsBuildDesktop(source, desktop, "windows", "amd64", identity.Version); err != nil {
		return payloadFile{}, err
	}
	payloadZip := filepath.Join(work, "payload.zip")
	if err := makePayloadZip(payloadZip, identity, []string{agent, desktop, noticePath, corePath}); err != nil {
		return payloadFile{}, err
	}
	payloadName := "dotway-" + identity.Version + "-windows-amd64-payload.zip"
	stagedPayload := filepath.Join(stage, payloadName)
	if err := copyFile(payloadZip, stagedPayload, 0o400); err != nil {
		return payloadFile{}, err
	}
	return fileDigest(stagedPayload)

}

// The Agent is a bundle of its own inside the App. macOS keeps a permission for
// one exact program and shows its name and icon next to it; a plain program
// next to the App's own one has neither.
const (
	macAgentBundle  = "Contents/Helpers/Dotway Agent.app"
	macAgentProgram = macAgentBundle + "/Contents/MacOS/dotway-agent"
	macAgentID      = "app.dotway.agent"
	macIconFile     = "Dotway.icns"
)

func macInfoPlist(identity releaseIdentity, entries string) []byte {
	marketingVersion, _, _ := strings.Cut(identity.Version, "-")
	return []byte(fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
%s<key>CFBundlePackageType</key><string>APPL</string>
<key>CFBundleShortVersionString</key><string>%s</string>
<key>CFBundleVersion</key><string>%s</string>
<key>DotwayProductVersion</key><string>%s</string>
<key>NSHighResolutionCapable</key><true/>
</dict></plist>
`, entries, marketingVersion, strconv.FormatUint(identity.BuildNumber, 10), identity.Version))
}

// stageMacIcon gives the App and the Agent the same colour icon. macOS lists
// Screen Recording under the App and Accessibility under the Agent.
func stageMacIcon(source, resources string) error {
	logo, err := os.ReadFile(filepath.Join(source, colourIcon))
	if err != nil {
		return err
	}
	icon, err := macColourIcon(logo)
	if err != nil {
		return fmt.Errorf("%s: %w", colourIcon, err)
	}
	return os.WriteFile(filepath.Join(resources, macIconFile), icon, 0o400)
}

func stageMacAgent(source, appRoot string, identity releaseIdentity, arch string) error {
	contents := filepath.Join(appRoot, macAgentBundle, "Contents")
	for _, dir := range []string{"MacOS", "Resources"} {
		if err := os.MkdirAll(filepath.Join(contents, dir), 0o700); err != nil {
			return err
		}
	}
	if err := goBuild(filepath.Join(source, "dotway-agent"), "./cmd/dotway-agent",
		filepath.Join(appRoot, macAgentProgram), "darwin", arch, agentReleaseLDFlags(identity)); err != nil {
		return err
	}
	if err := stageMacIcon(source, filepath.Join(contents, "Resources")); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(contents, "Info.plist"), macInfoPlist(identity, `<key>CFBundleName</key><string>Dotway Agent</string>
<key>CFBundleDisplayName</key><string>Dotway Agent</string>
<key>CFBundleIdentifier</key><string>`+macAgentID+`</string>
<key>CFBundleExecutable</key><string>dotway-agent</string>
<key>CFBundleIconFile</key><string>`+macIconFile+`</string>
<key>LSMinimumSystemVersion</key><string>12.0</string>
<key>LSUIElement</key><true/>
<key>NSScreenCaptureUsageDescription</key><string>Dotway shows this screen to your AI only while you allow Computer Use. You can stop it at any time.</string>
`), 0o400)
}

func buildMac(source, work, stage string, identity releaseIdentity, arch string, noticePath, corePath string) (artifact, error) {
	appRoot := filepath.Join(work, "mac-"+arch, "dotway.app")
	macos := filepath.Join(appRoot, "Contents", "MacOS")
	resources := filepath.Join(appRoot, "Contents", "Resources")
	if err := os.MkdirAll(macos, 0o700); err != nil {
		return artifact{}, err
	}
	if err := os.MkdirAll(resources, 0o700); err != nil {
		return artifact{}, err
	}
	if err := stageMacAgent(source, appRoot, identity, arch); err != nil {
		return artifact{}, err
	}
	if err := wailsBuildDesktop(source, filepath.Join(macos, "dotway"), "darwin", arch, identity.Version); err != nil {
		return artifact{}, err
	}
	if err := stageMacIcon(source, resources); err != nil {
		return artifact{}, err
	}
	if err := copyFile(noticePath, filepath.Join(resources, "THIRD_PARTY_NOTICES.txt"), 0o400); err != nil {
		return artifact{}, err
	}
	if err := copyFile(corePath, filepath.Join(resources, "CORE_THIRD_PARTY_NOTICES.txt"), 0o400); err != nil {
		return artifact{}, err
	}
	if err := os.WriteFile(filepath.Join(appRoot, "Contents", "Info.plist"), macInfoPlist(identity, `<key>CFBundleName</key><string>Dotway</string>
<key>CFBundleDisplayName</key><string>Dotway</string>
<key>CFBundleIdentifier</key><string>app.dotway.desktop</string>
<key>CFBundleExecutable</key><string>dotway</string>
<key>CFBundleIconFile</key><string>`+macIconFile+`</string>
<key>LSUIElement</key><false/>
`), 0o400); err != nil {
		return artifact{}, err
	}
	// Ad-hoc only: it names nobody, and the package stays an unsigned one.
	seal := exec.Command("go", "run", filepath.Join(source, macSealTool), "-app", appRoot)
	seal.Dir = filepath.Join(source, "dotway-agent")
	seal.Stdout, seal.Stderr = os.Stdout, os.Stderr
	if err := seal.Run(); err != nil {
		return artifact{}, fmt.Errorf("seal the macOS bundle: %w", err)
	}
	name := "dotway-" + identity.Version + "-darwin-" + arch + "-app.zip"
	target := filepath.Join(stage, name)
	if err := zipTree(target, filepath.Dir(appRoot), "dotway.app"); err != nil {
		return artifact{}, err
	}
	return describe(target, "darwin", arch, "app-zip", artifactSigning(identity), "manual-native-acceptance-pending")
}

func agentReleaseLDFlags(identity releaseIdentity) string {
	return strings.Join([]string{
		"-X", "dotway.dev/agent/internal/buildinfo.Version=" + identity.Version,
		"-X", "dotway.dev/agent/internal/buildinfo.BuildNumber=" + strconv.FormatUint(identity.BuildNumber, 10),
		"-X", "dotway.dev/agent/internal/buildinfo.Revision=" + identity.Revision,
		"-X", "dotway.dev/agent/internal/buildinfo.BuiltAt=" + identity.BuiltAt,
	}, " ")
}

func goBuild(dir, entry, out, goos, goarch, ldflags string) error {
	args := []string{"build", "-p=2", "-mod=readonly", "-trimpath", "-buildvcs=false"}
	if strings.TrimSpace(ldflags) != "" {
		args = append(args, "-ldflags", ldflags)
	}
	args = append(args, "-o", out, entry)
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=auto", "GOENV=off", "GOWORK=off", "GOFLAGS=", "GO111MODULE=on",
		"GOEXPERIMENT=", "GOMAXPROCS=2", "CGO_ENABLED=0", "GOOS="+goos, "GOARCH="+goarch)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("build %s/%s %s: %w", goos, goarch, entry, err)
	}
	return nil
}

func wailsBuildDesktop(source, out, goos, goarch, version string) error {
	wailsBin := strings.TrimSpace(os.Getenv("WAILS3"))
	if wailsBin == "" {
		var err error
		wailsBin, err = exec.LookPath("wails3")
		if err != nil {
			return errors.New("wails3 is required to build Dotway Desktop")
		}
	}
	desktopDir := filepath.Join(source, "dotway-desktop")
	var args []string
	switch goos {
	case "windows":
		args = []string{"task", "windows:build", "ARCH=" + goarch}
		_ = os.Remove(filepath.Join(desktopDir, "bin", "dotway.exe"))
	case "darwin":
		args = []string{"task", "darwin:build", "ARCH=" + goarch, "OUTPUT=" + out}
	case "linux":
		args = []string{"task", "linux:build", "ARCH=" + goarch, "OUTPUT=" + out}
	default:
		return fmt.Errorf("unsupported Wails target %s/%s", goos, goarch)
	}
	cacheRoot, err := os.UserCacheDir()
	if err != nil {
		return fmt.Errorf("resolve Wails build cache: %w", err)
	}
	wailsCache := filepath.Join(cacheRoot, "dotway", "go-build-wails-1.26.11")
	if err = os.MkdirAll(wailsCache, 0o700); err != nil {
		return fmt.Errorf("create Wails build cache: %w", err)
	}
	cmd := exec.Command(wailsBin, args...)
	cmd.Dir = desktopDir
	cmd.Env = append(os.Environ(),
		"PATH="+filepath.Dir(wailsBin)+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GOTOOLCHAIN=go1.26.11",
		"GOCACHE="+wailsCache,
		"GO111MODULE=on",
		"GOENV=off",
		"GOWORK=off",
		"GOFLAGS=",
		"DOTWAY_VERSION="+version,
	)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("build Wails Desktop %s/%s: %w", goos, goarch, err)
	}
	if goos == "windows" {
		built := filepath.Join(desktopDir, "bin", "dotway.exe")
		if err := copyFile(built, out, 0o700); err != nil {
			return fmt.Errorf("copy Wails Desktop %s/%s: %w", goos, goarch, err)
		}
	}
	return nil
}

func makePayloadZip(path string, identity releaseIdentity, files []string) error {
	manifest := payloadManifest{
		Schema: 2, Version: identity.Version, BuildNumber: identity.BuildNumber, Revision: identity.Revision,
		Channel: identity.Channel, BuiltAt: identity.BuiltAt,
	}
	for _, file := range files {
		item, err := fileDigest(file)
		if err != nil {
			return err
		}
		manifest.Files = append(manifest.Files, item)
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	dst, err := os.Create(path)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(dst)
	for _, file := range files {
		mode := fs.FileMode(0o755)
		if strings.HasSuffix(filepath.Base(file), "THIRD_PARTY_NOTICES.txt") {
			mode = 0o444
		}
		if err := zipFile(zw, file, filepath.Base(file), mode); err != nil {
			_ = zw.Close()
			_ = dst.Close()
			return err
		}
	}
	h, err := zw.CreateHeader(&zip.FileHeader{Name: "payload.json", Method: zip.Deflate})
	if err == nil {
		_, err = h.Write(append(raw, '\n'))
	}
	return errors.Join(err, zw.Close(), dst.Close())
}

func fileDigest(path string) (payloadFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return payloadFile{}, err
	}
	defer f.Close()
	hash := sha256.New()
	n, err := io.Copy(hash, f)
	if err != nil {
		return payloadFile{}, err
	}
	return payloadFile{Name: filepath.Base(path), Bytes: n, SHA256: hex.EncodeToString(hash.Sum(nil))}, nil
}

func artifactSigning(identity releaseIdentity) string {
	return "unsigned-" + identity.Channel
}

func describe(path, platform, arch, kind, signing, acceptance string) (artifact, error) {
	f, err := os.Open(path)
	if err != nil {
		return artifact{}, err
	}
	defer f.Close()
	hash := sha256.New()
	n, err := io.Copy(hash, f)
	if err != nil {
		return artifact{}, err
	}
	return artifact{Name: filepath.Base(path), Platform: platform, Arch: arch, Type: kind, Bytes: n,
		SHA256: hex.EncodeToString(hash.Sum(nil)), Signing: signing, Acceptance: acceptance}, nil
}

func unzip(path, dest string) error {
	r, err := zip.OpenReader(path)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, entry := range r.File {
		if !filepath.IsLocal(entry.Name) {
			return fmt.Errorf("unsafe archive path %q", entry.Name)
		}
		target := filepath.Join(dest, entry.Name)
		if entry.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o700); err != nil {
				return err
			}
			continue
		}
		if !entry.Mode().IsRegular() {
			return fmt.Errorf("unexpected source entry %q", entry.Name)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		in, err := entry.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			_ = in.Close()
			return err
		}
		_, copyErr := io.Copy(out, in)
		closeErr := errors.Join(out.Close(), in.Close())
		if err := errors.Join(copyErr, closeErr); err != nil {
			return err
		}
	}
	return nil
}

func zipTree(path, root, relative string) error {
	dst, err := os.Create(path)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(dst)
	base := filepath.Join(root, relative)
	err = filepath.WalkDir(base, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if entry.IsDir() {
			if name == relative {
				return nil
			}
			_, err := zw.Create(name + "/")
			return err
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("unexpected bundle entry %q", name)
		}
		return zipFile(zw, path, name, 0o755)
	})
	return errors.Join(err, zw.Close(), dst.Close())
}

func zipFile(zw *zip.Writer, path, name string, mode fs.FileMode) error {
	header := &zip.FileHeader{Name: filepath.ToSlash(name), Method: zip.Deflate}
	header.SetMode(mode)
	w, err := zw.CreateHeader(header)
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(w, f)
	return err
}

func copyFile(source, dest string, mode fs.FileMode) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	return errors.Join(copyErr, out.Close())
}

func stageDesktopIcon(source string) ([]byte, error) {
	raw, err := os.ReadFile(filepath.Join(source, filepath.FromSlash(appIcon)))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", appIcon, err)
	}
	icon, err := nativeDesktopIcon(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", appIcon, err)
	}
	// Wails owns Windows/macOS/Linux application resources. The release
	// builder only validates and returns the canonical PNG for the macOS
	// bundle assembled below; it must never recreate the removed Native Go UI.
	return icon, nil
}

// appIcon is the colour logo in a square, from scripts/brand/desktop-icons.
const appIcon = "dotway-desktop/build/appicon.png"

// meanColour is the average of an area of at least one pixel.
func meanColour(im image.Image, area image.Rectangle) color.Color {
	area.Max.X, area.Max.Y = max(area.Max.X, area.Min.X+1), max(area.Max.Y, area.Min.Y+1)
	var r, g, b, a, n uint32
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			pr, pg, pb, pa := im.At(x, y).RGBA() // premultiplied
			r, g, b, a, n = r+pr>>8, g+pg>>8, b+pb>>8, a+pa>>8, n+1
		}
	}
	return color.RGBA{R: uint8(r / n), G: uint8(g / n), B: uint8(b / n), A: uint8(a / n)}
}

func nativeDesktopIcon(raw []byte) ([]byte, error) {
	cfg, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil || min(cfg.Width, cfg.Height) < 32 || max(cfg.Width, cfg.Height) > 4096 {
		return nil, errors.New("expected a PNG between 32 and 4096 pixels on each side")
	}
	im, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	var transparent, coloured bool
	for y := 0; y < cfg.Height; y++ {
		for x := 0; x < cfg.Width; x++ {
			pixel := color.NRGBAModel.Convert(im.At(x, y)).(color.NRGBA)
			if pixel.A == 0 {
				transparent = true
				continue
			}
			coloured = coloured || max(pixel.R, pixel.G, pixel.B)-min(pixel.R, pixel.G, pixel.B) > 120
		}
	}
	if !transparent || !coloured {
		return nil, errors.New("expected the colour logo on a transparent background")
	}
	if cfg.Width == 256 && cfg.Height == 256 {
		return raw, nil
	}
	const size = 256
	longer := max(cfg.Width, cfg.Height)
	width := max(1, size*cfg.Width/longer)
	height := max(1, size*cfg.Height/longer)
	left, top := (size-width)/2, (size-height)/2
	icon := image.NewNRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			icon.Set(left+x, top+y, meanColour(im, image.Rect(x*cfg.Width/width, y*cfg.Height/height, (x+1)*cfg.Width/width, (y+1)*cfg.Height/height)))
		}
	}
	var buf bytes.Buffer
	err = png.Encode(&buf, icon)
	return buf.Bytes(), err
}

// macColourIcon draws the unchanged colour logo in the sizes that System
// Settings and the Finder ask for.
func macColourIcon(raw []byte) ([]byte, error) {
	logo, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	if b := logo.Bounds(); max(b.Dx(), b.Dy()) < 512 || b.Dy() > b.Dx() {
		return nil, errors.New("expected the wide colour logo of at least 512 pixels")
	}
	pictures := map[int][]byte{}
	var body []byte
	for _, entry := range []struct {
		kind string
		size int
	}{{"ic11", 32}, {"ic12", 64}, {"ic07", 128}, {"ic13", 256}, {"ic08", 256}, {"ic14", 512}, {"ic09", 512}} {
		if pictures[entry.size] == nil {
			var out bytes.Buffer
			if err = png.Encode(&out, shrinkCentred(logo, entry.size)); err != nil {
				return nil, err
			}
			pictures[entry.size] = out.Bytes()
		}
		body = append(body, entry.kind...)
		body = binary.BigEndian.AppendUint32(body, uint32(len(pictures[entry.size])+8))
		body = append(body, pictures[entry.size]...)
	}
	return append(binary.BigEndian.AppendUint32([]byte("icns"), uint32(len(body)+8)), body...), nil
}

// shrinkCentred averages the source pixels that each target pixel covers.
func shrinkCentred(src image.Image, size int) *image.NRGBA {
	b := src.Bounds()
	height := max(1, (size*b.Dy()+b.Dx()/2)/b.Dx())
	top := (size - height) / 2
	out := image.NewNRGBA(image.Rect(0, 0, size, size))
	for y := range height {
		y0, y1 := float64(y)*float64(b.Dy())/float64(height), float64(y+1)*float64(b.Dy())/float64(height)
		for x := range size {
			x0, x1 := float64(x)*float64(b.Dx())/float64(size), float64(x+1)*float64(b.Dx())/float64(size)
			var red, green, blue, alpha, area float64
			for sy := int(y0); sy < b.Dy() && float64(sy) < y1; sy++ {
				for sx := int(x0); sx < b.Dx() && float64(sx) < x1; sx++ {
					part := (min(y1, float64(sy+1)) - max(y0, float64(sy))) * (min(x1, float64(sx+1)) - max(x0, float64(sx)))
					r, g, bl, a := src.At(b.Min.X+sx, b.Min.Y+sy).RGBA() // premultiplied
					red, green, blue, alpha, area = red+part*float64(r), green+part*float64(g), blue+part*float64(bl), alpha+part*float64(a), area+part
				}
			}
			if alpha > 0 && area > 0 {
				out.SetNRGBA(x, top+y, color.NRGBA{R: uint8(255*red/alpha + .5), G: uint8(255*green/alpha + .5), B: uint8(255*blue/alpha + .5), A: uint8(alpha/area/257 + .5)})
			}
		}
	}
	return out
}

func validVersion(version string) bool {
	if len(version) > 54 || !versionRE.MatchString(version) {
		return false
	}
	_, pre, _ := strings.Cut(version, "-")
	for _, part := range strings.Split(pre, ".") {
		if len(part) > 1 && part[0] == '0' && strings.Trim(part, "0123456789") == "" {
			return false
		}
	}
	return true
}

func parseEdition(raw string) (desktop, headless bool, err error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "desktop":
		return true, false, nil
	case "headless":
		return false, true, nil
	case "all":
		return true, true, nil
	default:
		return false, false, fmt.Errorf("unsupported artifact edition %q (use desktop, headless, or all)", raw)
	}
}

func parseTargets(raw string) ([]string, error) {
	targets := strings.Split(raw, ",")
	seen := map[string]bool{}
	for _, target := range targets {
		switch target {
		case "windows-amd64", "darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64":
		default:
			return nil, fmt.Errorf("unsupported desktop package target %q", target)
		}
		if seen[target] {
			return nil, fmt.Errorf("duplicate desktop package target %q", target)
		}
		seen[target] = true
	}
	sort.Strings(targets)
	return targets, nil
}

func sbomBuildProfile(source, target string, buildDesktop, buildHeadless bool) (name, workDir string, err error) {
	switch {
	case buildDesktop && buildHeadless:
		name = "Dotway desktop and headless " + target
		workDir = filepath.Join(source, "dotway-agent")
	case buildDesktop:
		name = "Dotway desktop " + target
		workDir = filepath.Join(source, "dotway-desktop")
	case buildHeadless:
		name = "Dotway headless " + target
		workDir = filepath.Join(source, "dotway-agent")
	default:
		return "", "", errors.New("SBOM requires at least one artifact edition")
	}
	if info, statErr := os.Stat(workDir); statErr != nil || !info.IsDir() {
		if statErr == nil {
			statErr = errors.New("path is not a directory")
		}
		return "", "", fmt.Errorf("SBOM build directory %s: %w", workDir, statErr)
	}
	return name, workDir, nil
}

func writeSBOM(source, stage, target, revision, builtAt, cache string, binaries []string, buildDesktop, buildHeadless bool) (payloadFile, error) {
	name, workDir, err := sbomBuildProfile(source, target, buildDesktop, buildHeadless)
	if err != nil {
		return payloadFile{}, err
	}
	path := filepath.Join(stage, target+".spdx.json")
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o400)
	if err != nil {
		return payloadFile{}, err
	}
	args := append([]string{"run", filepath.Join(source, sbomTool), "-name", name,
		"-source-rev", revision, "-created", builtAt, "-module-cache", cache}, binaries...)
	cmd := exec.Command("go", args...)
	cmd.Dir = workDir
	cmd.Stdout, cmd.Stderr = out, os.Stderr
	if err := errors.Join(cmd.Run(), out.Close()); err != nil {
		return payloadFile{}, fmt.Errorf("write %s SBOM: %w", target, err)
	}
	return fileDigest(path)
}

const linuxAppArmorProfile = `abi <abi/4.0>,
include <tunables/global>

/usr/lib/dotway/dotway flags=(unconfined) {
  userns,
  include if exists <local/dotway-desktop>
}
`

const linuxAppArmorPostinst = `#!/bin/sh
set -e
if command -v apparmor_parser >/dev/null 2>&1 && [ -f /etc/apparmor.d/dotway-desktop ]; then
  apparmor_parser -r /etc/apparmor.d/dotway-desktop || true
fi
exit 0
`

const linuxAppArmorPrerm = `#!/bin/sh
set -e
case "${1:-}" in
  remove)
    # The background Agent of every signed-in user goes with the App, unless the
    # "dotway" command is installed too. It never blocks the removal.
    for session in /run/user/*; do
      user=$(id -un "$(basename "$session")" 2>/dev/null) || continue
      XDG_RUNTIME_DIR=$session DBUS_SESSION_BUS_ADDRESS=unix:path=$session/bus \
        timeout 30 runuser -u "$user" --preserve-environment -- env HOME="$(getent passwd "$user" | cut -d: -f6)" /usr/lib/dotway/dotway-agent __app-removed >/dev/null 2>&1 || true
    done
    ;;
esac
case "${1:-}" in
  remove|deconfigure)
    if command -v apparmor_parser >/dev/null 2>&1 && [ -f /etc/apparmor.d/dotway-desktop ]; then
      apparmor_parser -R /etc/apparmor.d/dotway-desktop || true
    fi
    ;;
esac
exit 0
`

func writeLinuxSandboxPackaging(root string) error {
	profileDir := filepath.Join(root, "etc", "apparmor.d")
	if err := os.MkdirAll(profileDir, 0o755); err != nil {
		return err
	}
	files := []struct {
		path string
		body string
		mode fs.FileMode
	}{
		{filepath.Join(profileDir, "dotway-desktop"), linuxAppArmorProfile, 0o644},
		{filepath.Join(root, "DEBIAN", "postinst"), linuxAppArmorPostinst, 0o755},
		{filepath.Join(root, "DEBIAN", "prerm"), linuxAppArmorPrerm, 0o755},
	}
	for _, file := range files {
		if err := os.WriteFile(file.path, []byte(file.body), file.mode); err != nil {
			return err
		}
	}
	return nil
}

// The Agent of the .deb needs these two libraries of the system. Ubuntu Desktop
// has both; a server without them keeps the static Agent of npm.
const (
	linuxGlibc   = "2.35" // Ubuntu 22.04
	linuxDepends = "dbus-user-session, libc6 (>= " + linuxGlibc + "), libgtk-4-1, libpipewire-0.3-0t64 | libpipewire-0.3-0 (>= 0.3.48), libwebkitgtk-6.0-4"
)

// buildLinuxAgent builds the Agent with the PipeWire reader, in a container of
// the oldest supported Ubuntu. Names and users are resolved by Go itself, as in
// the static Agent, so nothing else changes with cgo.
func buildLinuxAgent(source, out, copyright, arch, ldflags string) error {
	dir := filepath.Join(source, "dotway-agent")
	dockerfile, err := os.ReadFile(filepath.Join(source, filepath.FromSlash(linuxAgentImage)))
	if err != nil {
		return err
	}
	run := func(name string, stdin []byte, args ...string) error {
		cmd := exec.Command(name, args...)
		cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = dir, bytes.NewReader(stdin), os.Stdout, os.Stderr
		cmd.Env = append(os.Environ(), "GOTOOLCHAIN=auto", "GOENV=off", "GOWORK=off", "GOFLAGS=")
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("build the Linux Agent: %s %s: %w", name, args[0], err)
		}
		return nil
	}
	if err := run("go", nil, "mod", "download"); err != nil {
		return err
	}
	env := exec.Command("go", "env", "GOROOT", "GOMODCACHE")
	env.Dir = dir
	raw, err := env.Output()
	if err != nil {
		return fmt.Errorf("read the Go toolchain: %w", err)
	}
	goroot, cache, _ := strings.Cut(strings.TrimSpace(string(raw)), "\n")
	image := fmt.Sprintf("dotway-linux-agent-%s:%.12x", arch, sha256.Sum256(dockerfile))
	platform := "linux/" + arch
	if err := run("docker", dockerfile, "build", "--platform", platform, "-t", image, "-"); err != nil {
		return err
	}
	target := filepath.Dir(out)
	const script = `cp /usr/share/doc/libpipewire-0.3-dev/copyright "/out/copyright" && exec /goroot/bin/go build -p=2 -mod=readonly -trimpath -buildvcs=false -tags pipewire,netgo,osusergo -ldflags "$1" -o "/out/$2" ./cmd/dotway-agent`
	if err := run("docker", nil, "run", "--rm", "--platform", platform, "--network", "none", "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"-v", goroot+":/goroot:ro", "-v", cache+":/gomod:ro", "-v", dir+":/src:ro", "-v", target+":/out", "-w", "/src",
		"-e", "HOME=/tmp", "-e", "GOROOT=/goroot", "-e", "GOMODCACHE=/gomod", "-e", "GOCACHE=/tmp/go-build", "-e", "GOTOOLCHAIN=local", "-e", "GOENV=off", "-e", "GOWORK=off", "-e", "GOFLAGS=",
		"-e", "GOPROXY=off", "-e", "GOMAXPROCS=2", "-e", "CGO_ENABLED=1", image, "sh", "-c", script, "sh", ldflags, filepath.Base(out)); err != nil {
		return err
	}
	if err := os.Rename(filepath.Join(target, "copyright"), copyright); err != nil {
		return err
	}
	return checkLinuxAgent(out)
}

// checkLinuxAgent refuses an Agent that would not start where the package can be
// installed.
func checkLinuxAgent(path string) error {
	f, err := elf.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	libraries, err := f.ImportedLibraries()
	if err != nil {
		return err
	}
	sort.Strings(libraries)
	if got := strings.Join(libraries, " "); got != "libc.so.6 libpipewire-0.3.so.0" {
		return fmt.Errorf("the Linux Agent needs %q, which the package does not name", got)
	}
	symbols, err := f.ImportedSymbols()
	if err != nil {
		return err
	}
	for _, symbol := range symbols {
		if version, ok := strings.CutPrefix(symbol.Version, "GLIBC_"); ok && newerGlibc(version, linuxGlibc) {
			return fmt.Errorf("the Linux Agent needs glibc %s for %s, the package promises %s", version, symbol.Name, linuxGlibc)
		}
	}
	return nil
}

func newerGlibc(a, b string) bool {
	number := func(s string) int {
		major, minor, _ := strings.Cut(s, ".")
		x, _ := strconv.Atoi(major)
		minor, _, _ = strings.Cut(minor, ".")
		y, _ := strconv.Atoi(minor)
		return x*1000 + y
	}
	return number(a) > number(b)
}

func buildLinux(source, work, stage string, identity releaseIdentity, arch string) (artifact, error) {
	root := filepath.Join(work, "linux-"+arch)
	bin := filepath.Join(root, "usr", "lib", "dotway")
	doc := filepath.Join(root, "usr", "share", "doc", "dotway-desktop")
	app := filepath.Join(root, "usr", "share", "applications")
	for _, dir := range []string{bin, doc, app, filepath.Join(root, "DEBIAN")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return artifact{}, err
		}
	}
	if err := writeLinuxSandboxPackaging(root); err != nil {
		return artifact{}, err
	}
	agent, desktop := filepath.Join(bin, "dotway-agent"), filepath.Join(bin, "dotway")
	if err := buildLinuxAgent(source, agent, filepath.Join(doc, "PIPEWIRE-COPYRIGHT.txt"), arch, agentReleaseLDFlags(identity)); err != nil {
		return artifact{}, err
	}
	if err := wailsBuildDesktop(source, desktop, "linux", arch, identity.Version); err != nil {
		return artifact{}, err
	}
	for _, path := range []string{thirdPartyNotices, coreNotices} {
		if err := copyFile(filepath.Join(source, path), filepath.Join(doc, filepath.Base(path)), 0o644); err != nil {
			return artifact{}, err
		}
	}
	if err := os.WriteFile(filepath.Join(doc, "SOURCE"), []byte(identity.Revision+"\n"), 0o644); err != nil {
		return artifact{}, err
	}
	if err := stageLinuxLauncher(source, root); err != nil {
		return artifact{}, err
	}
	control := fmt.Sprintf("Package: dotway-desktop\nVersion: %s\nSection: utils\nPriority: optional\nArchitecture: %s\nMaintainer: Dotway\nDepends: %s\nDescription: Dotway desktop and native Go Agent\n Engineering package for GTK4 and WebKitGTK 6.0.\n",
		strings.Replace(identity.Version, "-", "~", 1)+"-"+strconv.FormatUint(identity.BuildNumber, 10), arch, linuxDepends)
	if err := os.WriteFile(filepath.Join(root, "DEBIAN", "control"), []byte(control), 0o644); err != nil {
		return artifact{}, err
	}
	name := "dotway-" + identity.Version + "-linux-" + arch + ".deb"
	target := filepath.Join(stage, name)
	stamp, err := time.Parse(time.RFC3339, identity.BuiltAt)
	if err != nil {
		return artifact{}, err
	}
	cmd := exec.Command("dpkg-deb", "--root-owner-group", "--uniform-compression", "-Zxz", "--build", root, target)
	cmd.Env = append(os.Environ(), "SOURCE_DATE_EPOCH="+strconv.FormatInt(stamp.Unix(), 10))
	if out, err := cmd.CombinedOutput(); err != nil {
		return artifact{}, fmt.Errorf("build DEB: %w: %s", err, out)
	}
	return describe(target, "linux", arch, "deb", artifactSigning(identity), "manual-native-acceptance-pending")
}

func releaseOrigins(gateway, portal string) (string, string, error) {
	gateway, portal = strings.TrimSpace(gateway), strings.TrimSpace(portal)
	if gateway == "" && portal == "" {
		return "", "", nil
	}
	if gateway == "" || portal == "" {
		return "", "", errors.New("gateway-origin and portal-origin must be configured together")
	}
	normalize := func(raw string) (string, error) {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			return "", errors.New("packaged endpoint must be an HTTPS origin without credentials, path, query or fragment")
		}
		u.Host = strings.ToLower(u.Host)
		return strings.TrimSuffix(u.String(), "/"), nil
	}
	var err error
	if gateway, err = normalize(gateway); err != nil {
		return "", "", fmt.Errorf("gateway-origin: %w", err)
	}
	if portal, err = normalize(portal); err != nil {
		return "", "", fmt.Errorf("portal-origin: %w", err)
	}
	return gateway, portal, nil
}

// Stage public distribution defaults only in the exact-revision build export.
// Explicit CLI arguments and registered Core profiles take precedence at runtime.
func stageReleaseOrigins(source, gateway, portal string) error {
	gateway, portal, err := releaseOrigins(gateway, portal)
	if err != nil || gateway == "" {
		return err
	}
	body := fmt.Sprintf("// Code generated by the Dotway release builder; DO NOT EDIT.\npackage main\n\nfunc init() {\n releaseGatewayOrigin = %q\n releasePortalOrigin = %q\n}\n", gateway, portal)
	path := filepath.Join(source, "dotway-desktop", "zz_release_environment.go")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("stage public release origins: %w", err)
	}
	_, err = io.WriteString(f, body)
	return errors.Join(err, f.Close())
}

func stageLinuxLauncher(source, root string) error {
	appDir := filepath.Join(root, "usr", "share", "applications")
	iconDir := filepath.Join(root, "usr", "share", "pixmaps")
	for _, dir := range []string{appDir, iconDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	launcher := filepath.Join(source, "dotway-desktop", "build", "linux", "dotway.desktop")
	if err := copyFile(launcher, filepath.Join(appDir, "dotway.desktop"), 0o644); err != nil {
		return fmt.Errorf("stage Linux launcher: %w", err)
	}
	icon, err := stageDesktopIcon(source)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(iconDir, "dotway.png"), icon, 0o644)
}
