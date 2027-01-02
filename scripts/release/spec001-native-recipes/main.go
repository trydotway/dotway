package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var versionRE = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

type recipeFile struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

type recipeManifest struct {
	Schema   int               `json:"schema"`
	Product  string            `json:"product"`
	Version  string            `json:"version"`
	Revision string            `json:"revision"`
	Files    []recipeFile      `json:"files"`
	Status   map[string]string `json:"status"`
}

func main() {
	version := flag.String("version", "", "product SemVer")
	revision := flag.String("revision", "", "exact 40-character lowercase Git SHA")
	out := flag.String("out", "", "existing absolute parent directory")
	flag.Parse()
	dest, err := generate(*version, *revision, *out)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(dest)
}

func generate(version, revision, out string) (string, error) {
	if !versionRE.MatchString(version) || len(version) > 54 {
		return "", errors.New("invalid product version")
	}
	decoded, err := hex.DecodeString(revision)
	if err != nil || len(decoded) != 20 || revision != strings.ToLower(revision) {
		return "", errors.New("revision must be a full lowercase Git SHA")
	}
	if !filepath.IsAbs(out) {
		return "", errors.New("out must be absolute")
	}
	if info, err := os.Stat(out); err != nil || !info.IsDir() {
		return "", errors.New("out must already exist")
	}
	dest := filepath.Join(out, "native-recipes-"+version+"-"+revision[:12])
	if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
		return "", errors.New("recipe destination already exists or is inaccessible")
	}
	if err := os.Mkdir(dest, 0o700); err != nil {
		return "", err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(dest)
		}
	}()

	files := map[string]string{
		"windows-msi.md": "Use scripts/release/windows-msi with the verified Windows payload from the same revision. See scripts/release/spec001-desktop/README.md.\n",
		"linux-rpm.spec": linuxRPMSpec(version),
		"macos-dmg.sh":   macOSDMGScript(),
		"android-apk.md": androidAPKPlan(),
	}
	var manifest recipeManifest
	manifest.Schema = 1
	manifest.Product = "dotway"
	manifest.Version = version
	manifest.Revision = revision
	manifest.Status = map[string]string{
		"windows_msi": "use-canonical-windows-msi-builder",
		"macos_dmg":   "recipe-ready-native-sign-notarize-required",
		"linux_rpm":   "recipe-ready-native-rpmbuild-required",
		"android_apk": "blocked-authoritative-shell-source-not-in-baseline",
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		path := filepath.Join(dest, name)
		mode := os.FileMode(0o600)
		if strings.HasSuffix(name, ".sh") {
			mode = 0o700
		}
		if err := os.WriteFile(path, []byte(files[name]), mode); err != nil {
			return "", err
		}
		sum := sha256.Sum256([]byte(files[name]))
		manifest.Files = append(manifest.Files, recipeFile{Name: name, SHA256: hex.EncodeToString(sum[:])})
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dest, "manifest.json"), append(raw, '\n'), 0o600); err != nil {
		return "", err
	}
	cleanup = false
	return dest, nil
}

func linuxRPMSpec(version string) string {
	rpmVersion := strings.ReplaceAll(strings.Split(version, "-")[0], "-", "_")
	return fmt.Sprintf(`Name:           dotway-desktop
Version:        %s
Release:        1%%{?dist}
Summary:        Dotway native Go desktop and Core Agent
License:        Proprietary
BuildArch:      %%{_arch}

%%description
Dotway engineering desktop package. Runtime remains native Go.

%%install
mkdir -p %%{buildroot}/usr/lib/dotway %%{buildroot}/usr/share/applications %%{buildroot}/usr/share/doc/dotway-desktop
install -m 0755 dotway %%{buildroot}/usr/lib/dotway/dotway
install -m 0755 dotway-agent %%{buildroot}/usr/lib/dotway/dotway-agent
install -m 0644 dotway.desktop %%{buildroot}/usr/share/applications/dotway.desktop
install -m 0644 THIRD_PARTY_NOTICES.txt CORE_THIRD_PARTY_NOTICES.txt %%{buildroot}/usr/share/doc/dotway-desktop/

%%files
/usr/lib/dotway/dotway
/usr/lib/dotway/dotway-agent
/usr/share/applications/dotway.desktop
/usr/share/doc/dotway-desktop/THIRD_PARTY_NOTICES.txt
/usr/share/doc/dotway-desktop/CORE_THIRD_PARTY_NOTICES.txt
`, rpmVersion)
}

func macOSDMGScript() string {
	return `#!/bin/sh
set -eu
: "${DOTWAY_APP:?set DOTWAY_APP to the staged Dotway.app}"
: "${DOTWAY_DMG:?set DOTWAY_DMG to the output dmg path}"
: "${DOTWAY_DEVELOPER_ID:?approved Developer ID Application identity required}"
: "${DOTWAY_NOTARY_PROFILE:?approved notarytool keychain profile required}"

codesign --force --options runtime --timestamp --sign "$DOTWAY_DEVELOPER_ID" "$DOTWAY_APP/Contents/Helpers/Dotway Agent.app"
codesign --force --options runtime --timestamp --sign "$DOTWAY_DEVELOPER_ID" "$DOTWAY_APP/Contents/MacOS/dotway"
codesign --force --options runtime --timestamp --sign "$DOTWAY_DEVELOPER_ID" "$DOTWAY_APP"

stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT INT TERM
cp -R "$DOTWAY_APP" "$stage/Dotway.app"
hdiutil create -fs HFS+ -volname Dotway -srcfolder "$stage" "$DOTWAY_DMG"
codesign --force --timestamp --sign "$DOTWAY_DEVELOPER_ID" "$DOTWAY_DMG"
xcrun notarytool submit "$DOTWAY_DMG" --keychain-profile "$DOTWAY_NOTARY_PROFILE" --wait
xcrun stapler staple "$DOTWAY_DMG"
spctl --assess --type open --context context:primary-signature -v "$DOTWAY_DMG"
`
}

func androidAPKPlan() string {
	return `# Android APK release recipe

Status: BLOCKED for this Spec001 baseline.

The authoritative Android UI shell is not present in the current app-productization baseline. Do not invent or reconstruct an APK wrapper around the Go mobile engine.

Before APK/AAB generation:
1. Import the separately reviewed Android shell source through the normal integration process.
2. Pin Android Gradle Plugin, Gradle wrapper, SDK/NDK and min/target SDK versions.
3. Keep enrollment, automation permission and Wireless Debugging consent user-controlled.
4. Produce an unsigned engineering APK first; verify package contents, version, SBOM/notices and native arm64 libraries.
5. Use approved signing material only at RC/Stable release; never embed keystore secrets in source or CI artifacts.
6. Run native device install/upgrade/uninstall and consent acceptance before advertising Android support.
`
}
