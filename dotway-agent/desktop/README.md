# Local Desktop Runtime SDK

The `dotway.dev/agent/desktop` package is a **local-only** API for one-shot desktop observation and bounded high-level input. Opening a runtime does not enroll a Dotway device, contact Gateway, start a listener, grant OS permissions or bypass the current user session.

## Synthetic mode

Use `ModeSynthetic` for deterministic development and tests. It provides an in-memory display and input backend, so no real desktop pixels or native input events are used.

```go
rt, err := desktop.Open(ctx, desktop.Options{Mode: desktop.ModeSynthetic})
targets, err := rt.Targets(ctx, desktop.TargetQuery{
    Kinds: []desktop.TargetKind{desktop.TargetDisplay},
    PrimaryOnly: true,
})
frame, err := rt.Display().Capture(ctx, desktop.CaptureRequest{
    Target: targets[0].ID,
    Output: desktop.Output{Format: desktop.FormatPNG},
})
```

A successful capture returns a fresh `FrameID`, target/session/topology generations, source/output geometry and image bytes. Pointer actions must use the exact observed Frame/Target context; stale generations are rejected.

## Auto / native mode

`ModeAuto` never self-grants permission. Capability discovery can report `unavailable`, `required`, `denied` or another typed state when the current process lacks a qualified authorized native adapter or OS consent.

Native integrations must preserve the host OS security model:

- Windows: current interactive desktop only; UIPI/elevated/secure targets remain authoritative.
- Linux X11: current authorized X session only; no access-control bypass.
- Linux Wayland: compositor/portal authorization only; no privileged `uinput` or X11 escape.
- macOS: Screen Recording / Accessibility consent remains OS-controlled; no TCC/SIP changes.

The public SDK does not accept native window handles, raw scan codes, arbitrary OS event packets or permission-bearing target identifiers.

## Error handling

Use `desktop.Category(err)` for stable categories such as `CONSENT_REQUIRED`, `SCOPE_DENIED`, `SESSION_UNAVAILABLE`, `PROTECTED_CONTENT`, `TARGET_CHANGED`, `BACKEND_UNAVAILABLE`, `INPUT_BLOCKED_BEFORE_SEND` and `INPUT_OUTCOME_UNKNOWN`.

A possibly dispatched input effect is never safe to replay automatically. `SEQUENCE_COMPLETED` means the native event sequence and cleanup completed; application outcome must be verified with a fresh observation.

## Privacy and lifecycle

Captures are request-owned and are not persisted by the runtime by default. `Close()` invalidates Target/Frame generations, fences new input and closes owned native/worker resources. Local Stop/revocation integration remains responsible for product-level authorization.
