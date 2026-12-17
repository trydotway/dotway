# Dotway Desktop and Agent

**[v2.0.0-rc.6 · Pre-release](https://github.com/trydotway/dotway/releases/tag/v2.0.0-rc.6)** · [All releases](https://github.com/trydotway/dotway/releases) · [Portal downloads](https://trydotway.com/portal/downloads) · [SHA-256 checksums](https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.6/SHA256SUMS)

**Dotway Desktop** includes the Agent. Install the app and use the connection switch. For terminal access alone, choose the Agent CLI archive.

This release candidate connects to production. It is intended for testing. Windows packages are unsigned and macOS apps are not notarized.

| System | Desktop | Agent CLI |
| --- | --- | --- |
| Windows x64 | [Setup EXE](https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.6/dotway-2.0.0-rc.6-windows-amd64-setup.exe) | [ZIP](https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.6/dotway-agent-2.0.0-rc.6-windows-amd64.exe.zip) |
| Windows Arm64 | — | [ZIP](https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.6/dotway-agent-2.0.0-rc.6-windows-arm64.exe.zip) |
| macOS Apple silicon | [App ZIP](https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.6/dotway-2.0.0-rc.6-darwin-arm64-app.zip) | [TAR.GZ](https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.6/dotway-agent-2.0.0-rc.6-darwin-arm64.tar.gz) |
| macOS Intel | [App ZIP](https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.6/dotway-2.0.0-rc.6-darwin-amd64-app.zip) | [TAR.GZ](https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.6/dotway-agent-2.0.0-rc.6-darwin-amd64.tar.gz) |
| Linux x64 | [DEB](https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.6/dotway-2.0.0-rc.6-linux-amd64.deb) | [TAR.GZ](https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.6/dotway-agent-2.0.0-rc.6-linux-amd64.tar.gz) |
| Linux Arm64 | — | [TAR.GZ](https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.6/dotway-agent-2.0.0-rc.6-linux-arm64.tar.gz) |

### Windows MSI upgrades

Starting with the MSI candidate, close the previous Dotway app, run the x64 MSI and launch Dotway from Start under the same Windows account. Installation is machine-wide. Each user's profile, device identity and preferences stay separate. Keep the previous version until the upgraded client is verified. The download table tracks the last verified public release.

### Agent CLI setup

Verify the archive, extract it and rename the executable to `dotway-agent` (`dotway-agent.exe` on Windows). Add its folder to your PATH. Run `dotway-agent version` to check the installation, then follow Add Device in the Portal.

Dotway Agent is the public native client that runs on a user's own device and connects that device to Dotway.

This repository is the public trust surface for device-side Dotway software. The hosted control plane, Portal, authentication, billing and internal deployment systems are not part of this repository.

## Why this source is public

Users should be able to inspect the code that runs on their computers, build it themselves, verify release provenance, fork it for their own needs and review security-sensitive changes.

## Build from source

```bash
cd dotway-agent
go test ./...
go vet ./...
go build ./cmd/dotway-agent
```

The Go toolchain requirement is declared by `dotway-agent/go.mod`.

## Desktop builds

The Wails v3 app bundles the native Agent. Use the Go toolchain specified by each module, Wails CLI v3.0.0 and Node 22. Linux builds require GTK4 and WebKitGTK 6.0 development headers. macOS builds require macOS and the Xcode command line tools. The [release workflow](.github/workflows/release.yml) records the exact build commands and pinned actions.

## Official releases

Use GitHub Releases for official public binaries. Each release is expected to include SHA-256 checksums, SBOM, GitHub provenance/attestation and platform signing status.

Stable releases are promoted only after UAT enrollment, reconnect, upgrade and rollback acceptance. Development and RC builds are never silently promoted to stable.

## Verify provenance

For every official release, check:

1. the tag/version;
2. SHA-256 against `SHA256SUMS`;
3. GitHub artifact attestation/provenance;
4. Sigstore bundle when supplied;
5. platform code-signing/notarization state described in the release notes.

## Security

Do not open a public issue for an unpatched vulnerability. Follow [SECURITY.md](SECURITY.md).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Changes that affect behavior should start with an issue or discussion so design and compatibility can be reviewed first.

## License

Public client source in this repository is licensed under BSD-3-Clause. See [LICENSE](LICENSE).
