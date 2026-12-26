<p align="center">
  <img src="assets/brand/dotway-hero.svg" alt="Dotway — open-source desktop agent for AI computer use" width="100%" />
</p>

<p align="center">
  <strong>Let the AI you choose work on your own computer, where you can see it and stop it.</strong><br/>
  Open-source Agent, command line and desktop app for Windows, macOS and Linux. Works with MCP clients such as ChatGPT and Claude.
</p>

<p align="center">
  <a href="LICENSE"><img alt="License: Apache-2.0" src="https://img.shields.io/badge/license-Apache--2.0-5B5BD6?style=flat-square"></a>
  <a href="https://github.com/trydotway/dotway/releases/latest"><img alt="Latest release" src="https://img.shields.io/github/v/release/trydotway/dotway?style=flat-square&color=orange"></a>
  <a href="https://www.npmjs.com/package/dotway"><img alt="npm" src="https://img.shields.io/npm/v/dotway?style=flat-square"></a>
</p>

<p align="center">
  <a href="https://trydotway.com/">Website</a> ·
  <a href="https://trydotway.com/en/download">Download</a> ·
  <a href="https://github.com/trydotway/dotway/releases">Releases</a> ·
  <a href="SECURITY.md">Security</a> ·
  <a href="CONTRIBUTING.md">Contributing</a>
</p>

---

## What Dotway does

Dotway runs on your computer and gives the AI agents you connect a controlled way to work there: read and edit files, run commands, and see and control the screen.

- **You approve every computer** in the Dotway Portal, and you can take that back at any time.
- **A badge on the screen** names what the AI does right now. Its Stop button ends it at once.
- **Every AI has a pointer of its own** on Windows, in its colour and with its name, so you see who works where.
- **Work side by side.** On Windows, an AI can click and draw in a window behind yours while your mouse, your keyboard and the window in front stay with you.
- **Out of reach on purpose:** sign-in and permission windows, password managers, Windows Security, and programs that run as administrator while Dotway does not.

Approving a computer gives broad access: agents act with the rights of your user account. Approve only computers and agents you trust.

## Install

### Command line

```sh
npm install -g dotway
dotway up
```

Windows, macOS and Linux, x64 and arm64. You need Node.js 18 or newer to install it; the Agent itself is a native program. [All commands](bootstrap/npm/README.md)

### Desktop app

| System | Newest package |
| --- | --- |
| **Windows x64** | [MSI](https://trydotway.com/downloads/desktop/latest/windows-x64) |
| **Linux x64** | [DEB](https://trydotway.com/downloads/desktop/latest/linux-x64) |
| **macOS, Apple silicon** | [App ZIP](https://trydotway.com/downloads/desktop/latest/macos-arm64) (2.0.0-rc.11) |
| **macOS, Intel** | [App ZIP](https://trydotway.com/downloads/desktop/latest/macos-x64) (2.0.0-rc.11) |

Dotway 2.0.0 is a release candidate. The Windows packages are not code signed yet and the macOS apps are not notarized, so your system may warn before the installation.

## What is open source and what is not

| Open source in this repository, Apache-2.0 | Proprietary, offered as Dotway Cloud |
| --- | --- |
| The Agent: every tool that touches your computer | The server that connects AI clients with your computers |
| The command line | Accounts, sign-in, policy and the Portal |
| The desktop app | Teams, billing and enterprise operations |
| The tools that build and package them | |

The part that runs on your computer is open, so you can read it, build it and change it. The released client connects to Dotway Cloud. This repository does not contain a server to host yourself.

## Build from source

The Go version is in `dotway-agent/go.mod`.

```sh
cd dotway-agent
go vet ./...
go test ./...
go build ./cmd/dotway-agent
```

**npm packages**, for all six platforms, from a clean commit:

```sh
go run scripts/release/spec013-npm/main.go -version 2.0.0-rc.29 -out /absolute/new/directory
```

**Desktop app**: Wails CLI 3.0.0 and Node.js 22, on Linux also the headers of GTK 4 and WebKitGTK 6.0. See [the build tool](scripts/release/spec001-desktop/README.md).

### Check a release against this source

Builds are reproducible. The notes of a release name its source commit. For 2.0.0-rc.29 this gives the `dotway.exe` of the npm package `@trydotway/cli-win32-x64`:

```sh
cd dotway-agent
B=dotway.dev/agent/internal/buildinfo
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 GOAMD64=v1 GOWORK=off GOFLAGS= go build -mod=readonly -trimpath -buildvcs=false \
  -ldflags "-s -w -X $B.Version=2.0.0-rc.29 -X $B.Revision=550ee0238c5dae7ad7e7cba8509afe7945432d06 -X $B.BuiltAt=2026-12-26T10:26:49Z" \
  -o dotway.exe ./cmd/dotway-agent
sha256sum dotway.exe
# eef1573d5d28b7aa055d54a91864644eab1383e7493551a5c4f846706b9a1e87
```

`Revision` is the commit of the internal repository the release was built from.

## Releases

Every release has `SHA256SUMS` and SPDX component lists. 2.0.0-rc.28 and 2.0.0-rc.29 were built outside of GitHub Actions, so they have no GitHub build attestation; use the check above. The tag `v2.0.0-rc.28` was made before this source was published and points to the source of 2.0.0-rc.11.

## Security

Please do not open a public issue for a vulnerability. [SECURITY.md](SECURITY.md) says how to report one.

## Contributing

Contributions are welcome. Start with [CONTRIBUTING.md](CONTRIBUTING.md), and open an issue first when you want to change behavior.

## License

Apache License 2.0, see [LICENSE](LICENSE). Notices of third-party components are in [third_party](third_party). The license does not cover the Dotway name and logo, or Dotway Cloud.
