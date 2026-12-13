# dotway npm bootstrap

`npx dotway` is an optional one-shot installer for the native Dotway Agent. **Node.js/npm is not a Dotway runtime dependency.**

## Trust model

The bootstrap does not download Dotway private source, does not install Go, and does not compile Dotway on the user's machine. Each npm release pins the exact public GitHub Release asset URL, byte size and SHA-256 for every supported OS/architecture.

Normal install flow:

1. detect OS/architecture;
2. select the pinned native artifact from `manifest/native-release.json`;
3. download only over HTTPS from the allowlisted GitHub release hosts;
4. enforce bounded redirects, public DNS resolution, exact byte size and SHA-256;
5. inspect the archive path before extraction;
6. atomically replace/repair the native Agent;
7. run the native `version` self-check;
8. preserve the existing enrollment identity/state;
9. optionally configure native OS autostart;
10. Node/npm exits; subsequent Dotway execution is native Go only.

The manifest is fail-closed. A package cannot install until its exact public release artifacts are built, attested, reviewed and pinned.

## Commands

```text
npx dotway
npx dotway install [--no-autostart] [--yes]
npx dotway enroll --server https://mcp.trydotway.com
npx dotway status
npx dotway diagnostics
npx dotway uninstall
```

For UAT the Portal supplies `--server https://mcp-uat.trydotway.com`.

## Build from source instead

Developers who want to modify Dotway should clone the public source repository and build GoCore directly. The npm bootstrap intentionally does not provide a hidden build-from-private-source path.

## Publishing

The package must be published through npm Trusted Publishing/OIDC from the public GitHub repository. Long-lived npm publish tokens are not an approved release path.

RC packages use the `next` dist-tag. Only an accepted stable release may be promoted to `latest`.
