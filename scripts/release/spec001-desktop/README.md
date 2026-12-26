# Exact-revision Desktop packages

Run this builder from the repository root after committing the complete candidate. The builder rejects a release script that differs from the requested commit, requires `--version` to match the Stable or RC value in that commit's `release/dotway-release.json`, archives that exact source, builds outside the checkout, verifies payload hashes and publishes into a new immutable version/revision directory. Product version, build number, Git revision and build timestamp are separate metadata.

```sh
WAILS3="$HOME/go/bin/wails3" go run ./scripts/release/spec001-desktop/main.go \
  --revision <full-lowercase-commit-sha> \
  --version 2.0.0-rc.1 \
  --out /absolute/existing/release-parent \
  --targets windows-amd64,linux-amd64 \
  --edition all \
  --gateway-origin https://mcp-uat.trydotway.com \
  --portal-origin https://uat.trydotway.com
```

`--edition desktop` preserves the existing Desktop packages, `--edition headless` produces native Go Core/CLI ZIP archives without Wails/WebView/Node, and `--edition all` emits both from the same exact source revision. Headless archives contain one canonical `dotway` (`dotway.exe` on Windows), notices, README and a hash-bound `headless.json` manifest. Native service installation and platform acceptance remain release gates; an archive alone is not a qualified OS package.

The public endpoint flags are optional but must be supplied together as HTTPS origins. They are recorded in the schema-2 build manifest and compiled into a generated Go file **only inside the archived Desktop build export**. They contain no credentials. Explicit arguments and the existing registered Core profile take precedence. A Headless-only build intentionally rejects packaged endpoint flags; enrollment uses an explicit approved server or its existing same-device profile. Builds without endpoint flags keep development defaults.

## Windows x64 MSI

The cross-build writes a temporary Windows payload ZIP, its SHA-256 and SPDX inventory. The native Windows worker validates the payload against the same commit, version, channel and manifest, then produces one MSI. Keep the ZIP and intermediate PC manifest in the build workspace. Only the resulting MSI and final manifest belong in the Windows release. The independent CLI archive remains available. The old EXE template is retained only for regression fixtures.

Use the pinned WiX 5.0.2 tool and matching UI extension archives from the release workflow. Verify both hashes before extraction. With the original package directory in `$pc`, the full source commit in `$revision`, the exact release version in `$version`, and absolute DLL paths in `$wix` and `$ui`, run from the repository root on Windows.

```powershell
New-Item -ItemType Directory -Path desktop-dist
go run ./scripts/release/windows-msi/main.go -manifest "$pc/manifest.json" -version $version -revision $revision -wix $wix -ui $ui -out desktop-dist
if ($LASTEXITCODE -ne 0) { throw "MSI build failed" }
Copy-Item "$pc/*.spdx.json","$pc/*NOTICES.txt" -Destination desktop-dist
./scripts/release/windows-msi/verify.ps1 -Directory desktop-dist
```

The verifier extracts an administrative image and checks every installed file plus the Desktop and Agent version outputs. The optional `-Lifecycle` switch requires an empty GitHub-hosted Windows runner. It exercises silent installation, repair and removal with a synthetic profile. Avoid activating a release candidate on a user's machine during build validation.

The Windows Installer version uses `major.minor.(256 * patch + slot)`. The RC number uses slots 1 through 254 and Stable uses 255. Invalid inputs fail the build. Windows Explorer and both binaries expose the product SemVer. A failed major upgrade rolls back within the Windows Installer transaction. For a manual rollback to an earlier MSI, remove the current version and use a retained verified installer. Do not uninstall the device identity or replace profile files.

Linux DEB packages include the reviewed desktop entry and its matching PNG icon under the normal application/pixmap directories. GTK4, WebKitGTK 6.0 and dbus user-session dependencies are declared. Ordinary launch selects the current user's registered Core profile; startup discovery does not enroll a device or change its identity. Native acceptance still needs the exact package and a supported desktop environment.

The final manifest labels the RC as unsigned until the platform signing step is qualified. The product version, build number, revision, channel and time remain in the installed payload manifest. Linux uses the build number as the Debian revision. Production catalog promotion is a separate operation.

Run the release-builder tests from this directory with `GO111MODULE=off go test -race .`. Inert installer fixtures validate transaction, rollback and launch behavior without starting a real Desktop. Native registry and real connected-state checks are separate evidence.
