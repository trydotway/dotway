# Third-party license compliance

Dotway's public client uses BSD-3-Clause for its first-party source. Third-party libraries retain their own licenses, copyright notices, patent terms and redistribution conditions.

The initial automated allowlist for the GoCore runtime is Apache-2.0, BSD-2-Clause, BSD-3-Clause, ISC and MIT. These are the observed approved categories for the baseline dependency audit, not an assertion that other OSI licenses are inherently unsuitable. Unknown or new license identifiers, missing license text, copyleft or other additional obligations require explicit legal/maintainer review before release.

Run `bash scripts/license-audit.sh /absolute/new-output-dir` from a public clone to audit the six release targets. The report is generated from the actual Go executable dependency graph, not just direct requirements. The scanner is version-pinned and uses the project Go toolchain. The npm shim is checked for unexpected runtime/optional/peer/bundled dependencies. CI also reviews dependency changes.

The audit output contains per-target CSV reports and collected original license/notice files. Release maintainers must include applicable notices, including the Go runtime license and patent notice, with distributed packages and preserve them through installation. Review non-Go/embedded/native assets and build-system dependencies separately; automation is not a legal opinion and does not guarantee every third-party obligation has been covered. An SBOM alone is not a substitute for required notices.

Do not remove or alter upstream notices, silently ignore unknown licenses, or relicense third-party code. Record any exception and its scope before introducing the dependency.
