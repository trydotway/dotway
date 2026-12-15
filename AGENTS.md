# Dotway Agent public repository rules

- This repository contains only the public device-side trust surface. Do not add hosted Gateway, Portal, Auth, Billing, private deployment, internal Specs/evidence, credentials, device/account records or private operational material.
- Public release source must remain independently buildable and reviewable.
- Preserve authorization, revocation, audit, safe OS privilege boundaries and backward-compatible/versioned wire contracts.
- Every behavior change requires tests. Native-platform claims require real platform evidence.
- Official artifacts must be built from the public tag/commit and accompanied by checksums, SBOM and provenance/attestation. Stable platform packages also require the applicable signing/notarization gate.
- Never commit secrets. Security vulnerabilities should be reported through the private channel in SECURITY.md, not a public issue.
- Forks/custom builds are welcome under BSD-3-Clause, but must not imply official Dotway endorsement.
- Publish every RC and stable version to GitHub Releases with its platform downloads, checksums, SBOM and provenance. RCs are prereleases. Confirm the Latest label for the newest approved stable. A tag alone is incomplete.
- Verify anonymous downloads for each OS and architecture, including macOS Intel and Apple Silicon. Keep the README and Portal download links aligned with that release.
- Desktop releases use the checked-in Wails sources and the Windows, Linux and macOS recipes in this tree. Build the Agent and Desktop packages from the same release source. Publish all supported installers, Agent archives and their SBOMs on GitHub. Desktop packages must have the same production origins as the release manifest.
