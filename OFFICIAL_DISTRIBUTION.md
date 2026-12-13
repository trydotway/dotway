# Official distribution and release integrity

The official public source and release record is https://github.com/trydotway/dotway/releases. The official npm bootstrap package is intended to be `dotway` at https://www.npmjs.com/package/dotway; availability and channel are determined by published releases, not by this policy.

A build from a fork or local source is a legitimate custom build, but it is not an official signed Dotway distribution. Never claim official signing or endorsement for a custom build.

## Verify a release

- Confirm the repository owner, exact release tag and public commit. Compare release version, artifact name, OS and architecture with the release manifest.
- Verify the published SHA-256 checksum and GitHub artifact attestation, when supplied, against the official repository. Verify the signed checksum index and platform signature/notarization where required.
- Use only reviewed release artifacts. Do not proceed on a hash, size, provenance, signature, version or channel mismatch.
- Stable distribution requires the supported platform signature/notarization, SBOM, third-party license notices, clean source export, security gates, and documented native install/enroll/update/rollback acceptance.
- RC/dev are test channels. Unsigned or unverified candidates must never be promoted to stable or npm latest.
- npm must bootstrap the matching approved native artifact and verify its pinned integrity; it must not fetch private source or require a Go compiler in normal installation.

Report suspected tampering privately through [SECURITY.md](SECURITY.md).
