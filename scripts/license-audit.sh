#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
out="${1:?usage: bash scripts/license-audit.sh /new/output-dir [os-arch]}"
target="${2:-all}"
out="$(realpath -m "$out")"
if [[ -e "$out" ]]; then
  echo "License audit output directory must not already exist" >&2
  exit 1
fi
mkdir -p "$out"
cd "$root/dotway-agent"
# Use the same exact Go toolchain for the scanner and target dependency graph.
goroot="$(go env GOROOT)"
export GOROOT="$goroot"
export PATH="$goroot/bin:$PATH"
export GOTOOLCHAIN=local CGO_ENABLED=0
tools="$(mktemp -d)"
trap 'rm -rf "$tools"' EXIT
GOBIN="$tools" go install github.com/google/go-licenses/v2@v2.0.1
case "$target" in
  all) targets=(linux-amd64 linux-arm64 windows-amd64 windows-arm64 darwin-amd64 darwin-arm64) ;;
  linux-amd64|linux-arm64|windows-amd64|windows-arm64|darwin-amd64|darwin-arm64) targets=("$target") ;;
  *) echo "Unsupported audit target: $target" >&2; exit 1 ;;
esac
for key in "${targets[@]}"; do
  dest="$out/$key"
  mkdir "$dest"
  GOOS="${key%-*}" GOARCH="${key#*-}" "$tools/go-licenses" report --ignore dotway.dev/agent ./cmd/dotway-agent > "$dest/licenses.csv" 2> "$dest/scanner.log" || {
    cat "$dest/scanner.log" >&2
    exit 1
  }
  python3 - "$dest/licenses.csv" <<'PY'
import csv, sys
allowed = {"Apache-2.0", "BSD-2-Clause", "BSD-3-Clause", "ISC", "MIT"}
with open(sys.argv[1], encoding="utf-8", newline="") as f:
    rows = list(csv.reader(f))
if not rows:
    sys.exit("Empty dependency license inventory")
for row in rows:
    if len(row) != 3 or not row[0] or not row[1] or row[2] not in allowed:
        sys.exit(f"Unreviewed or unknown dependency license: {row!r}")
print(f"LICENSE_AUDIT_PASS {len(rows)} groups")
PY
  GOOS="${key%-*}" GOARCH="${key#*-}" "$tools/go-licenses" save --ignore dotway.dev/agent --save_path="$dest/third-party" ./cmd/dotway-agent >> "$dest/scanner.log" 2>&1 || {
    cat "$dest/scanner.log" >&2
    exit 1
  }
  cp "$root/LICENSE" "$dest/LICENSE-Dotway"
  mkdir "$dest/go-runtime"
  cp "$goroot/LICENSE" "$goroot/PATENTS" "$dest/go-runtime/"
done
python3 - "$root/bootstrap/npm/package.json" <<'PY'
import json, sys
with open(sys.argv[1], encoding="utf-8") as f:
    data = json.load(f)
for key in ("dependencies", "optionalDependencies", "peerDependencies", "bundledDependencies", "bundleDependencies"):
    if data.get(key):
        sys.exit(f"Unexpected npm runtime dependency field: {key}")
if data.get("license") != "BSD-3-Clause":
    sys.exit("Unexpected npm package license")
print("NPM_LICENSE_AUDIT_PASS (no declared runtime dependencies)")
PY
echo "LICENSE_AUDIT_COMPLETE: $out"
