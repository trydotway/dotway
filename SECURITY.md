# Security Policy

## Reporting a vulnerability

Please do not disclose an unpatched security vulnerability in a public issue, discussion or pull request.

Use GitHub private vulnerability reporting when it is enabled for this repository. If that channel is unavailable, use the security contact published on https://trydotway.com/.

Include the affected version, operating system, reproducible steps, security impact and any proof-of-concept material needed to validate the report.

## Supported releases

Security fixes are prioritized for the current stable release and any release candidate that is still under active UAT. Older development snapshots may be unsupported.

## Release integrity

Official Dotway public binaries are expected to be traceable to a public source commit and accompanied by checksums, SBOM and provenance/attestation. Stable platform packages must also meet the platform signing/notarization gate described in release notes.

If a checksum, signature, provenance record or release source identity does not match, do not install the artifact and report it privately.
