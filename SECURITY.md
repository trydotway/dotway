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

## Coordinated disclosure

Use [Report a vulnerability](https://github.com/trydotway/dotway/security/advisories/new) to contact the maintainers privately. Include a minimal, authorized reproduction and avoid unrelated personal data, live credentials or third-party systems. Maintain confidentiality until a remediation and disclosure plan is agreed. Maintainers should acknowledge reports, triage severity, coordinate fixes and credit researchers with permission. Publish a security advisory after remediation when appropriate; a report is not itself evidence of a vulnerability. Do not test against other users or devices without authorization.

See the [Code signing policy](CODE_SIGNING.md) and [Official distribution policy](OFFICIAL_DISTRIBUTION.md).
