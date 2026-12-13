# Code signing policy

Dotway aims to make official client releases independently verifiable. The public client is BSD-3-Clause licensed; the hosted control plane is separate and is outside the signing scope.

## Current status

Platform signing and notarization are release gates. A release candidate may be explicitly labeled unsigned for testing. Unsigned artifacts must not be represented as signed, stable or endorsed by a signing provider. Community code-signing sponsorship is under evaluation; no certificate or provider approval is claimed until it is granted and verified.

## Build and approval

- Official source and build instructions are published at https://github.com/trydotway/dotway.
- Build from the exact reviewed public tag; publish checksums, SBOM and provenance. Include applicable third-party license and notice documents.
- Maintainers approve signing requests after checking the source, artifacts and platform acceptance. Use MFA, least privilege and protected workflows. Signing keys must stay in the approved managed signing service or hardware-backed key store; never publish or copy them into source.
- A signing approval must be recorded by a designated human release approver. Do not allow arbitrary pull requests, fork workflows or hidden proprietary components to access signing credentials.
- For a compromised signing identity or invalid signature, suspend distribution, notify users and the provider, and publish a verified advisory and remediation.

## Privacy and user control

See https://trydotway.com/en/privacy and [SECURITY.md](SECURITY.md). Device enrollment and computer operations must remain authorized by the user; document system changes, data transfer, service installation and uninstallation. Signing-provider privacy requirements must be evaluated against actual behavior before certification.

See [Official distribution](OFFICIAL_DISTRIBUTION.md) for verification instructions.
