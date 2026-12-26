# Dotway release version

`dotway-release.json` is the canonical source of the Dotway release line. `dotway-agent/internal/release/source_generated.go` is generated from it and must never be edited by hand; unstamped GoCore builds derive their development version from those generated constants. The Desktop/installer release builder also validates the exact committed copy of this file and refuses a `--version` that is not its Stable or RC value.

| Field | Meaning |
|---|---|
| `stable` | The Stable release this line delivers (`2.0.0`). |
| `rc` | The current release candidate for that Stable release (`2.0.0-rc.1`, then `2.0.0-rc.2`, …). It must be a prerelease of `stable`. |

After changing this file, run `go generate ./internal/release` from `dotway-agent/`; tests verify that the generated GoCore constants still match the canonical JSON.

## Numbering rules (SemVer 2.0)

- Bug fix only: increase the patch number (`2.0.1`).
- Backward-compatible feature: increase the minor number (`2.1.0`).
- Incompatible change: increase the major number (`3.0.0`).
- Acceptance builds before a Stable release are `X.Y.Z-rc.N`; an RC always sorts below its Stable release.

Development builds that are not produced by the release builder report `<stable>-dev` (for example `2.0.0-dev`).

## Build metadata is not part of the version

The build number, source revision (Git SHA) and build date are separate GoCore build metadata. They are reported by `dotway-agent diagnostics` and heartbeat `build_info`; they never appear inside the version string. Installed package metadata is read from `payload.json`, and a Desktop version is reported only when the installed Desktop binary hash matches that manifest.

- Build number: the number of commits in the built revision (`git rev-list --count`), so later exact-source builds of the line have a monotonic build identity.

The exact-revision Desktop builder now implements the shared release/build identity boundary for packaged QA artifacts:

- Windows payload/setup: product release identity remains `X.Y.Z-rc.N`; `payload.json` carries build number, exact Git revision, channel and build date separately, and GoCore is stamped with the same fields. Windows PE `FileVersion` policy and cross-version downgrade policy remain separate release-hardening work.
- Linux DEB: package `Version` is `X.Y.Z~rc.N-<build>` for an RC (or `X.Y.Z-<build>` for Stable), while Dotway runtime still reports only the canonical product version. Native package lifecycle acceptance remains required.
- macOS: `CFBundleShortVersionString` stays the marketing `X.Y.Z`, `CFBundleVersion` uses the build number, and `DotwayProductVersion` records the full canonical product version.

Protocol, API and schema versions (for example capability protocol `013.1`) are independent and do not follow the product version. Dotway Mobile keeps its own label until a mobile build ships in the same release.
