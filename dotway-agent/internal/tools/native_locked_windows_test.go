package tools

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

func verifyLockedToolFixtureBinary(t *testing.T) {
	t.Helper()
	if strings.TrimSpace(os.Getenv("DOTWAY_NATIVE_LEASE")) == "" {
		t.Fatal("locked tool fixture requires an explicit machine lease reference")
	}
	expected, err := hex.DecodeString(strings.TrimSpace(os.Getenv("DOTWAY_NATIVE_FIXTURE_SHA256")))
	if err != nil || len(expected) != sha256.Size {
		t.Fatal("locked tool fixture requires the exact test executable SHA-256")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal("cannot identify locked tool fixture executable")
	}
	file, err := os.Open(executable)
	if err != nil {
		t.Fatal("cannot open locked tool fixture executable")
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		t.Fatal("cannot hash locked tool fixture executable")
	}
	if !strings.EqualFold(hex.EncodeToString(digest.Sum(nil)), hex.EncodeToString(expected)) {
		t.Fatal("locked tool fixture executable differs from the approved SHA-256")
	}
}

// This opt-in native test is read-only and runs only while the approved
// Windows fixture host is locked. It proves the MCP tool layer does not turn a
// protected LockApp frame into a successful screenshot or in-scope window.
func TestNativeWindowsLockedToolLayer(t *testing.T) {
	if os.Getenv("DOTWAY_NATIVE_LOCKED_TOOL_QA") != "1" {
		t.Skip("set DOTWAY_NATIVE_LOCKED_TOOL_QA=1 only on an approved locked Windows fixture")
	}
	verifyLockedToolFixtureBinary(t)
	v := &visionRuntime{backend: computer.New(), scopes: deviceGrant{}, watches: make(map[desktopActor]*desktopWatch)}
	ctx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{
		Actor: "spec009-native-locked-fixture", DeviceID: "spec009-windows-fixture", ComputerUse: true,
	})

	result, err := v.desktopCapabilities(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	state := result.(map[string]any)["structuredContent"].(map[string]any)
	reason, _ := state["reason"].(string)
	if state["available"] != false || state["code"] != "UNAVAILABLE" ||
		state["golden_control"] != true || state["local_stop"] != true ||
		!strings.Contains(reason, "locked or a protected authentication surface") {
		t.Fatalf("locked desktop capabilities were not fail-closed: %#v", state)
	}

	if _, err := v.screenGetActiveWindow(ctx, nil); !errors.Is(err, computer.ErrUnavailable) ||
		!strings.Contains(err.Error(), "locked or a protected authentication surface") {
		t.Fatalf("active-window tool exposed a protected surface: %v", err)
	}
	if _, err := v.screenCapture(ctx, nil); !errors.Is(err, computer.ErrUnavailable) ||
		!strings.Contains(err.Error(), "locked or a protected authentication surface") {
		t.Fatalf("capture tool did not fail before protected pixels: %v", err)
	}
	if v.frame != nil {
		t.Fatal("locked capture published or cached a desktop frame")
	}
}
