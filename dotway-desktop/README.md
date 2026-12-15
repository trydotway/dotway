# Dotway Desktop

Dotway Desktop is the shared **Wails v3 / NetBird-style application** for Windows, macOS and Linux. The Wails presentation talks to the native Go Core through a single lifecycle controller. The installer bundles both compiled binaries, so an end user does **not** install Go or a Go toolchain; Go is required only on engineering build machines.

## Connection lifecycle

- The first Connect action creates the device identity when needed, starts Gateway enrollment and opens the verification URL. After Gateway acceptance, Desktop installs or repairs the per-user background integration, starts Core and waits until the UI reports **Connected**.
- Turning the main switch off persists the user's stopped intent and stops the background connection. Pairing and Device ID remain, so turning it on reconnects without another enrollment.
- **Log out profile** stops Core, attempts Gateway revocation, removes local pairing and private identity, and requires a fresh enrollment on the next Connect.
- CLI and Apps use the same Go Core lifecycle: `connect --background` or `service start` turns the accepted connection on; `disconnect` or `service stop` turns it off without losing enrollment; `logout` removes the profile.

## Canonical application policy

The root Wails application and `frontend/` are the only product desktop UI. The former Native Go/Win32 dashboard has been removed and is not a release fallback. Windows, macOS and Linux packages must be built through `wailsBuildDesktop`; `scripts/qa/spec001-wails-canonical.sh` enforces this boundary.

Default View provides the Dotway brand, one connection switch and status. Advanced View adds the sanitized activity panel. Settings owns Connection, Privacy & Permissions, Computer Use, Interface, Updates, Diagnostics and profile logout. Quit closes the UI without changing the current Core connection.

## Build and check

Use the pinned Go toolchain and Wails v3 CLI. Run the repository developer gate, which generates bindings, builds the frontend, verifies the Wails canonical boundary, and runs Go tests/vet/build. Release packaging stages `dotway`, `dotway-agent`, notices, SBOM and provenance; installers must never download or install a Go SDK on customer machines.
