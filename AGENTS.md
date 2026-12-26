# Rules of the public Dotway repository

- This repository holds the client only: the Agent, the command line, the desktop app and the tools that build them, under Apache-2.0. Do not add the source of the server, the Portal, accounts or billing, internal specifications, credentials, device or account records, or private operational material.
- The source has to build and pass its tests from this repository alone.
- Keep device authorization, revocation, audit, the privilege boundaries of the operating system and versioned wire contracts.
- Every change of behavior needs tests. A claim about a platform needs evidence from that platform.
- Never commit secrets. Report vulnerabilities as SECURITY.md says, not in a public issue.
- Forks and own builds are welcome, but must not look like official Dotway releases.
- A release names the public commit of its source and has checksums and SPDX files. A new tag starts no build by itself.
