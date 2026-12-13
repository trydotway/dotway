# Dotway Agent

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

## Project governance

- [Trademark and brand use](TRADEMARK.md)
- [Contributor DCO and review](CONTRIBUTING.md)
- [Third-party license compliance](THIRD_PARTY_LICENSES.md)
- [Code signing policy](CODE_SIGNING.md)
- [Official distribution and verification](OFFICIAL_DISTRIBUTION.md)
- [Security reporting](SECURITY.md)
