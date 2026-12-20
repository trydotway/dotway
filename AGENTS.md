# Dotway Core public repository rules

- This public BSD-3-Clause repository contains device-side Core Agent, native CLI, Desktop client and reviewed build/bootstrap inputs. Gateway, Portal, Auth, Billing, private deployment, internal Specs/evidence and runtime/account data are outside this repository.
- Keep public source independently buildable. Preserve authorization, revocation, audit, safe OS privilege boundaries and versioned wire contracts.
- Official CLI and Apps are immutable GitHub Releases in trydotway/dotway. The first-party Dotway catalog and optional npm bootstrap identify the exact same version, OS/architecture and byte hashes.
- NPX is a one-shot native installer, not a JavaScript runtime or an OS trust bypass. Publish through the established npm Trusted Publisher/OIDC workflow; RC uses next and never silently changes latest.
- The owner permits unsigned RC10 prereleases. Record actual signing/notarization state, source, SHA-256, SBOM/provenance and native QA limits. No incomplete/unsigned package is Stable or Latest.
- Native-platform claims require real platform evidence. Do not disable SmartScreen, Gatekeeper, SIP or consent controls to pass a test.
- Keep the existing native builders and platform recipes. Any byte change invalidates previous hashes and byte-specific acceptance.
- Never commit secrets or internal operational material. Follow SECURITY.md for private reporting.
- Preserve historical commits/tags/releases; never force-push, retag or overwrite immutable release assets.
- Forks/custom builds are welcome under BSD-3-Clause and must not imply official Dotway endorsement.
