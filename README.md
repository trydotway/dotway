<p align="center">
  <img src="assets/brand/dotway-hero.svg" alt="Dotway — open-source desktop agent for AI computer use" width="100%" />
</p>

<p align="center">
  <strong>Give AI agents a secure, auditable path to your computer.</strong><br/>
  Open-source local agent + desktop app for Windows, macOS and Linux. Built for MCP, computer use and managed Dotway Cloud.
</p>

<p align="center">
  <a href="LICENSE"><img alt="License: Apache-2.0" src="https://img.shields.io/badge/license-Apache--2.0-5B5BD6?style=flat-square"></a>
  <a href="https://github.com/trydotway/dotway/releases/tag/v2.0.0-rc.8"><img alt="Release: v2.0.0-rc.8" src="https://img.shields.io/badge/release-v2.0.0--rc.8-orange?style=flat-square"></a>
  <img alt="Windows" src="https://img.shields.io/badge/Windows-x64-0078D4?style=flat-square&logo=windows11&logoColor=white">
  <img alt="macOS" src="https://img.shields.io/badge/macOS-Intel%20%7C%20Apple%20Silicon-111111?style=flat-square&logo=apple&logoColor=white">
  <img alt="Linux" src="https://img.shields.io/badge/Linux-x64-FCC624?style=flat-square&logo=linux&logoColor=111111">
  <img alt="MCP" src="https://img.shields.io/badge/MCP-ready-8B5CF6?style=flat-square">
</p>

<p align="center">
  <a href="https://trydotway.com/">Website</a> ·
  <a href="https://trydotway.com/portal/downloads">Downloads</a> ·
  <a href="https://github.com/trydotway/dotway/releases">Releases</a> ·
  <a href="SECURITY.md">Security</a> ·
  <a href="CONTRIBUTING.md">Contributing</a>
</p>

---

## What is Dotway?

**Dotway is the open-source device-side trust layer for AI agents.** It runs on a user's own computer and provides a controlled bridge between an AI client and local capabilities such as screen capture, keyboard, mouse, files and other approved tools.

The local Agent and Desktop app are open source so users can inspect what runs on their machines, build it themselves, review security-sensitive changes and verify release provenance.

The hosted **Dotway Cloud** remains a separate managed service for convenience, fleet management, authentication, policy, relay, billing and enterprise operations.

| What Dotway gives you | Why it matters |
| --- | --- |
| **Auditable local Agent** | Inspect the exact code that runs on the device. |
| **Computer use** | Give authorized agents screen, keyboard, mouse and local-tool capabilities. |
| **MCP-first integration** | Connect MCP-capable AI clients without building a device-control stack from scratch. |
| **Cross-platform Desktop + CLI** | Use a desktop app or headless Agent on Windows, macOS and Linux. |
| **Managed cloud optional** | Self-manage the client or connect it to Dotway Cloud for a ready-to-run experience. |
| **Release provenance** | Verify checksums, SBOM and GitHub build provenance for official releases. |

## How it works

```mermaid
flowchart LR
    AI["AI client<br/>ChatGPT · Claude · Gemini · IDE"] -->|MCP / approved tools| DW["Dotway Agent<br/>open source"]
    DW --> PC["Your computer<br/>Windows · macOS · Linux"]
    DW -. optional managed connection .-> CLOUD["Dotway Cloud<br/>Portal · fleet · policy · relay"]

    style DW fill:#5B5BD6,color:#fff,stroke:#8B8BFF,stroke-width:2px
    style AI fill:#161823,color:#fff,stroke:#34384A
    style PC fill:#161823,color:#fff,stroke:#34384A
    style CLOUD fill:#221A38,color:#fff,stroke:#7C5CFC
```

**Local first:** sensitive device actions happen through the Agent running on the user's machine. Dotway Cloud is not required to understand or audit the device-side source.

## Download Dotway

Current public release: **v2.0.0-rc.8** · [release notes](https://github.com/trydotway/dotway/releases/tag/v2.0.0-rc.8) · [all releases](https://github.com/trydotway/dotway/releases) · [SHA-256 checksums](https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.8/SHA256SUMS)

| System | Desktop app | Agent CLI |
| --- | --- | --- |
| **Windows x64** | [Windows Installer (MSI)](https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.8/dotway-2.0.0-rc.8-windows-amd64.msi) | [ZIP](https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.8/dotway-agent-2.0.0-rc.8-windows-amd64.exe.zip) |
| **Windows Arm64** | — | [ZIP](https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.8/dotway-agent-2.0.0-rc.8-windows-arm64.exe.zip) |
| **macOS Apple silicon** | [App ZIP](https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.8/dotway-2.0.0-rc.8-darwin-arm64-app.zip) | [TAR.GZ](https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.8/dotway-agent-2.0.0-rc.8-darwin-arm64.tar.gz) |
| **macOS Intel** | [App ZIP](https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.8/dotway-2.0.0-rc.8-darwin-amd64-app.zip) | [TAR.GZ](https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.8/dotway-agent-2.0.0-rc.8-darwin-amd64.tar.gz) |
| **Linux x64** | [DEB](https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.8/dotway-2.0.0-rc.8-linux-amd64.deb) | [TAR.GZ](https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.8/dotway-agent-2.0.0-rc.8-linux-amd64.tar.gz) |
| **Linux Arm64** | — | [TAR.GZ](https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.8/dotway-agent-2.0.0-rc.8-linux-arm64.tar.gz) |

> **RC notice:** v2.0.0-rc.8 is a pre-release connected to production for testing. Windows packages are currently unsigned and macOS apps are not notarized. Check release notes before deploying broadly.

### Windows MSI upgrade

Close the previous Dotway app, run the x64 MSI and launch Dotway from Start under the same Windows account. Installation is machine-wide; each user's profile, device identity and preferences remain separate. Keep the previous version until the upgraded client is verified.

### Agent CLI setup

Verify the archive, extract it and rename the executable to `dotway-agent` (`dotway-agent.exe` on Windows). Add its folder to `PATH`, then run:

```bash
dotway-agent version
```

Follow **Add Device** in the Dotway Portal to enroll the machine.

## Open Core, with a clear trust boundary

```text
OPEN SOURCE — this repository          MANAGED DOTWAY CLOUD
────────────────────────────          ─────────────────────────
Agent / GoCore                         Portal
Desktop app                            Control plane
Computer-use client                    Managed relay
CLI + bootstrap                        Organizations / policy
Release tooling                        Billing / enterprise ops
```

The client stays open because it runs on your computer. The managed service is where Dotway provides operational convenience: hosted infrastructure, fleet management, authentication, policy and support.

## Why this source is open

Users should be able to:

- inspect the code that can access their computer;
- build the Agent and Desktop app themselves;
- verify release artifacts and provenance;
- review security-sensitive changes;
- fork the client for their own environment;
- integrate the device-side layer into a broader AI stack.

## Build from source

### Agent

```bash
cd dotway-agent
go test ./...
go vet ./...
go build ./cmd/dotway-agent
```

The required Go toolchain is declared in `dotway-agent/go.mod`.

### Desktop

The Wails v3 desktop app bundles the native Agent. Use the Go toolchain declared by each module, **Wails CLI v3.0.0** and **Node 22**.

- **Linux:** GTK4 and WebKitGTK 6.0 development headers.
- **macOS:** macOS with Xcode command line tools.
- **Windows:** use the repository release workflow and packaging configuration for native builds.

The [release workflow](.github/workflows/release.yml) records the release build path and pinned actions.

## Release integrity

Official releases are expected to publish:

- **SHA-256 checksums**;
- **SBOM**;
- **GitHub build provenance / attestation**;
- **Sigstore bundle** when supplied;
- platform signing/notarization status in the release notes.

Stable releases are promoted only after the required UAT, reconnect, upgrade and rollback acceptance. Development and RC builds are never silently treated as stable.

## Security

Please **do not open a public issue for an unpatched vulnerability**. Follow [SECURITY.md](SECURITY.md) for the reporting process.

## Contributing

Contributions are welcome. Start with [CONTRIBUTING.md](CONTRIBUTING.md); behavior-changing work should begin with an issue or discussion so design, compatibility and security implications can be reviewed first.

## License

Dotway client source in this repository is licensed under the **Apache License 2.0**. See [LICENSE](LICENSE).

---

<p align="center">
  <strong>Dotway</strong> — open source where trust matters, managed where convenience matters.<br/>
  <a href="https://trydotway.com/">trydotway.com</a>
</p>
