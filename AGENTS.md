# Dotway Agent public repository rules

- This repository contains only the public device-side trust surface. Do not add hosted Gateway, Portal, Auth, Billing, private deployment, internal Specs/evidence, credentials, device/account records or private operational material.
- Public release source must remain independently buildable and reviewable.
- Preserve authorization, revocation, audit, safe OS privilege boundaries and backward-compatible/versioned wire contracts.
- Every behavior change requires tests. Native-platform claims require real platform evidence.
- Official artifacts must be built from the public tag/commit and accompanied by checksums, SBOM and provenance/attestation. Stable platform packages also require the applicable signing/notarization gate.
- Never commit secrets. Security vulnerabilities should be reported through the private channel in SECURITY.md, not a public issue.
- Forks/custom builds are welcome under BSD-3-Clause, but must not imply official Dotway endorsement.

## OSS governance

Preserve BSD-3-Clause first-party licensing and upstream license notices. Use DCO 1.1 and never forge a human sign-off. A new dependency must pass the six-target runtime license audit and dependency review. Follow TRADEMARK.md, CODE_SIGNING.md, OFFICIAL_DISTRIBUTION.md and SECURITY.md. Never claim a certificate, registered mark, ownership or signed release without verifiable evidence. Do not publish private infrastructure or proprietary code within the signed public client.
