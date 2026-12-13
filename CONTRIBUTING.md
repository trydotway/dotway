# Contributing to Dotway Agent

Thanks for helping improve the software that runs on Dotway users' own devices.

## Start with an issue or discussion

Behavior changes should start with an issue or discussion before a large pull request. This lets maintainers review security boundaries, protocol compatibility and platform impact early.

## Development

```bash
cd dotway-agent
go test ./...
go vet ./...
```

Add tests for behavior changes. Platform-specific changes must not claim native acceptance without evidence on that platform.

## Pull requests

- keep changes focused;
- do not include credentials, private Dotway control-plane code or internal deployment material;
- preserve device authorization, revocation, audit and OS privilege boundaries;
- keep wire-contract changes backward compatible or explicitly versioned;
- include tests and user-visible release notes when appropriate;
- allow CI/security checks to complete before merge.

Public contributions are reviewed independently before inclusion in an official release.

## Developer Certificate of Origin (DCO)

Each contributor must personally certify the right to submit their changes under the project license by following [DCO 1.1](https://developercertificate.org/). Add a matching sign-off trailer to each commit with `git commit -s`; configure your own name and email first. A sign-off is a legal certification, not a cryptographic signature.

Do not sign for another person, fabricate a certification, or automatically certify AI-generated changes on a person's behalf. An accountable human must review provenance and certify that they have the right to contribute. Automated dependency changes must be reviewed and recreated or signed off by an authorized human contributor in a compliant commit before merge. The project uses DCO rather than a separate CLA for now; any future CLA requires explicit owner and legal review.

New dependencies must pass [third-party license review](THIRD_PARTY_LICENSES.md).
