#!/bin/sh
set -eu
usage() { echo "usage: $0 <dotway-app.zip> <version> <output-dir>" >&2; exit 2; }
[ "$#" -eq 3 ] || usage
archive=$1
version=$2
out=$3
case "$version" in ''|*[!A-Za-z0-9._+-]*) echo "invalid version" >&2; exit 2 ;; esac
[ "$(uname -s)" = "Darwin" ] || { echo "native macOS packaging requires Darwin" >&2; exit 69; }
[ -f "$archive" ] || usage
[ -d "$out" ] || usage
for tool in ditto pkgbuild hdiutil shasum; do command -v "$tool" >/dev/null 2>&1 || { echo "missing $tool" >&2; exit 69; }; done
work=$(mktemp -d "${TMPDIR:-/tmp}/dotway-package.XXXXXX")
trap 'rm -rf "$work"' EXIT HUP INT TERM
ditto -x -k "$archive" "$work"
app="$work/dotway.app"
[ -x "$app/Contents/MacOS/dotway" ] || { echo "invalid Dotway app bundle" >&2; exit 65; }
[ -s "$app/Contents/Resources/THIRD_PARTY_NOTICES.txt" ] || { echo "Dotway app bundle is missing third-party notices" >&2; exit 65; }
arch=$(uname -m)
case "$arch" in x86_64) label=amd64 ;; arm64) label=arm64 ;; *) echo "unsupported architecture $arch" >&2; exit 69 ;; esac
pkg="$out/dotway-$version-darwin-$label.pkg"
dmg="$out/dotway-$version-darwin-$label.dmg"
pkgbuild --component "$app" --install-location /Applications --identifier app.dotway.desktop --version "$version" "$pkg"
hdiutil create -quiet -fs HFS+ -volname Dotway -srcfolder "$app" "$dmg"
printf '%s\n' 'UNSIGNED ENGINEERING ARTIFACTS - signing/notarization remains a release gate.'
shasum -a 256 "$pkg" "$dmg"
