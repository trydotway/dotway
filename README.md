# Dotway Core — Agent, CLI and Apps

Dotway Core is free, open-source device-side software under [BSD-3-Clause](LICENSE). Download the native app or use the optional CLI installer, then connect to your chosen supported Dotway service.

[Download](https://trydotway.com/en/download) · [Tải xuống](https://trydotway.com/vi/download) · [Releases](https://github.com/trydotway/dotway/releases) · [Report a bug](https://github.com/trydotway/dotway/issues) · [Feedback](https://tally.so/r/o9B8QN)

## Open Core and Dotway Cloud

| Option | What you receive | Who operates it |
| --- | --- | --- |
| Free Core | Native Agent/CLI/Desktop source and released packages; inspect, build, modify and run the core on your own devices or servers | You operate your devices, infrastructure and updates |
| Dotway Cloud | The hosted service and managed operating experience | Dotway operates the hosted service; account plans govern service entitlements |

This repository contains the client core. It does not contain the hosted Gateway, Portal, authentication, billing or internal deployment systems. It is not a distribution of a complete self-hosted control plane. Enterprise administration, integrations or dedicated support are available only when explicitly offered by the service; no SLA is implied by this repository.

## Install

Use the Download page for the exact currently published version, OS/architecture, checksum and release status. Native Apps and CLI are distinct methods; missing packages are shown as unavailable.

| System | Native Apps | CLI |
| --- | --- | --- |
| Windows | Published x64 MSI; other architectures only when listed and qualified | Native Agent archive or the version-pinned npm bootstrap |
| macOS Intel / Apple silicon | Published app ZIP or PKG, labelled with its actual signing/notarization and QA state | Matching native Agent archive or qualified npm bootstrap |
| Linux | Published DEB for the named distro/architecture combinations | Matching native Agent archive or qualified npm bootstrap |

The Download page supplies the exact published NPX command. The bootstrap downloads a pinned native Agent and verifies size/SHA-256; Node/npm exits after bootstrap and is not the installed runtime. Enrollment is a separate step and preserves the existing device identity.

## RC releases

RC10 is intended for release acceptance, not Stable. The owner permits unsigned RC packages. Check each release's actual signature/notarization status and native QA limits. Unsigned software can be blocked by operating-system policy; NPX does not make a native executable signed. Do not disable operating-system protections.

A source archive, cross-build or checksum alone is not native installation/connection evidence. Each release records its qualified platform scope. Existing versions and byte hashes are immutable.

## Build from source

```sh
cd dotway-agent
go test ./...
go vet ./...
go build ./cmd/dotway-agent
```

Use the toolchain declared in each module. Desktop builds use the checked-in Wails sources and native recipes; see [.github/workflows/release.yml](.github/workflows/release.yml) for pinned build inputs.

## Verify and contribute

Verify the exact tag/public commit, SHA-256, SBOM/build provenance, native-platform qualification and signing/notarization state supplied with a release. These are separate checks.

Read [CONTRIBUTING.md](CONTRIBUTING.md) for issues and contributions and [SECURITY.md](SECURITY.md) for private vulnerability reports. The BSD-3-Clause license applies to the client source in this repository; it does not license the private hosted control plane.
