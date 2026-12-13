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
