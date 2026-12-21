package policy

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestComputerUseStateLocalStopWinsStaleRemoteEnable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "computer-use-state.json")
	base := time.Unix(1800000000, 0).UTC()
	remote := ComputerUseState{
		Schema: computerUseStateSchema, Enabled: true, Revision: base.UnixNano(),
		Source: "portal", UpdatedAt: base,
	}
	if _, changed, err := applyRemoteComputerUseStateAt(path, remote, false, base); err != nil || !changed {
		t.Fatalf("initial remote state changed=%v err=%v", changed, err)
	}
	stopped, err := setLocalComputerUseStateAt(path, false, "local_stop", base.Add(time.Second))
	if err != nil || stopped.Enabled || stopped.Revision <= remote.Revision {
		t.Fatalf("local stop state=%+v err=%v", stopped, err)
	}
	got, changed, err := applyRemoteComputerUseStateAt(path, remote, false, base.Add(2*time.Second))
	if err != nil || changed || got.Enabled || got.Revision != stopped.Revision {
		t.Fatalf("stale remote enable changed=%v got=%+v err=%v", changed, got, err)
	}
}

func TestComputerUseStateNewerPortalReenableAfterSyncedStop(t *testing.T) {
	path := filepath.Join(t.TempDir(), "computer-use-state.json")
	base := time.Unix(1800000100, 0).UTC()
	stopped, err := setLocalComputerUseStateAt(path, false, "local_stop", base)
	if err != nil {
		t.Fatal(err)
	}
	echoAt := base.Add(time.Second)
	echo := ComputerUseState{
		Schema: computerUseStateSchema, Enabled: false,
		Revision: max(stopped.Revision, echoAt.UnixNano()),
		Source:   "local_stop", UpdatedAt: time.Unix(0, max(stopped.Revision, echoAt.UnixNano())).UTC(),
	}
	synced, changed, err := applyRemoteComputerUseStateAt(path, echo, false, echoAt)
	if err != nil || !changed || synced.Enabled || synced.SyncStatus != "synced" {
		t.Fatalf("stop echo changed=%v got=%+v err=%v", changed, synced, err)
	}
	reenableAt := echo.UpdatedAt.Add(time.Second)
	remote := ComputerUseState{
		Schema: computerUseStateSchema, Enabled: true,
		Revision: reenableAt.UnixNano(),
		Source:   "portal", UpdatedAt: reenableAt,
	}
	got, changed, err := applyRemoteComputerUseStateAt(path, remote, false, reenableAt)
	if err != nil || !changed || !got.Enabled || got.Revision != remote.Revision {
		t.Fatalf("remote reenable changed=%v got=%+v err=%v", changed, got, err)
	}
}

func TestComputerUseStateLegacyBlockedMigratesDisabled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "computer-use-state.json")
	base := time.Unix(1800000200, 0).UTC()
	remote := ComputerUseState{
		Schema: computerUseStateSchema, Enabled: true, Revision: base.UnixNano(),
		Source: "portal", UpdatedAt: base,
	}
	got, changed, err := applyRemoteComputerUseStateAt(path, remote, true, base.Add(time.Second))
	if err != nil || !changed || got.Enabled || got.Source != "migration" || got.Revision <= remote.Revision {
		t.Fatalf("migration changed=%v got=%+v err=%v", changed, got, err)
	}
}

func TestComputerUseStateLocalStopCannotEnable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "computer-use-state.json")
	if _, err := setLocalComputerUseStateAt(path, true, "local_stop", time.Now()); err == nil {
		t.Fatal("local stop enabled Computer Use")
	}
}

func TestComputerUseStateAuthoritativeEchoMarksLocalRevisionSynced(t *testing.T) {
	path := filepath.Join(t.TempDir(), "computer-use-state.json")
	base := time.Unix(1800000300, 0).UTC()
	local, err := setLocalComputerUseStateAt(path, false, "local_stop", base)
	if err != nil {
		t.Fatal(err)
	}
	if local.SyncStatus != "pending" || local.LastSyncAt != nil {
		t.Fatalf("local state should be pending before Gateway echo: %+v", local)
	}
	echo := ComputerUseState{
		Schema: computerUseStateSchema, Enabled: local.Enabled, Revision: local.Revision,
		Source: local.Source, UpdatedAt: local.UpdatedAt,
	}
	got, changed, err := applyRemoteComputerUseStateAt(path, echo, false, base.Add(time.Second))
	if err != nil || !changed || got.SyncStatus != "synced" || got.LastSyncAt == nil {
		t.Fatalf("authoritative echo changed=%v got=%+v err=%v", changed, got, err)
	}
}

func TestComputerUseStateCorruptExplicitStateFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "computer-use-state.json")
	if err := os.WriteFile(path, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if computerUseEnabledAt(path, true) {
		t.Fatal("corrupt explicit Computer Use state widened legacy-enabled access")
	}
}

func TestComputerUseStateMissingFileUsesLegacyFallback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "computer-use-state.json")
	if !computerUseEnabledAt(path, true) {
		t.Fatal("missing state file did not preserve legacy enabled fallback")
	}
	if computerUseEnabledAt(path, false) {
		t.Fatal("missing state file widened legacy disabled fallback")
	}
}

func TestComputerUseStatePendingLocalStopWinsHigherRemoteEnableUntilEcho(t *testing.T) {
	path := filepath.Join(t.TempDir(), "computer-use-state.json")
	base := time.Unix(1800000400, 0).UTC()
	stopped, err := setLocalComputerUseStateAt(path, false, "local_stop", base)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a Gateway clock ahead of the device. Until the stop is echoed,
	// a numerically newer remote enable is still causally older than this
	// local fence and must not re-enable the device.
	remoteEnableAt := base.Add(30 * time.Second)
	remoteEnable := ComputerUseState{
		Schema: computerUseStateSchema, Enabled: true,
		Revision: remoteEnableAt.UnixNano(), Source: "portal", UpdatedAt: remoteEnableAt,
	}
	got, changed, err := applyRemoteComputerUseStateAt(path, remoteEnable, false, remoteEnableAt)
	if err != nil || changed || got.Enabled || got.Revision != stopped.Revision || got.SyncStatus != "pending" {
		t.Fatalf("higher remote enable overrode pending Local Stop: changed=%v got=%+v err=%v", changed, got, err)
	}

	// The authenticated Gateway echo of local_stop may carry a higher
	// authoritative revision. Once synced, a later explicit owner enable is
	// allowed to advance normally.
	echoAt := remoteEnableAt.Add(time.Second)
	echo := ComputerUseState{
		Schema: computerUseStateSchema, Enabled: false,
		Revision: remoteEnable.Revision + 1, Source: "local_stop", UpdatedAt: time.Unix(0, remoteEnable.Revision+1).UTC(),
	}
	synced, changed, err := applyRemoteComputerUseStateAt(path, echo, false, echoAt)
	if err != nil || !changed || synced.Enabled || synced.SyncStatus != "synced" {
		t.Fatalf("local-stop echo did not synchronize: changed=%v got=%+v err=%v", changed, synced, err)
	}
	laterAt := echo.UpdatedAt.Add(time.Second)
	later := ComputerUseState{
		Schema: computerUseStateSchema, Enabled: true,
		Revision: laterAt.UnixNano(), Source: "portal", UpdatedAt: laterAt,
	}
	reenabled, changed, err := applyRemoteComputerUseStateAt(path, later, false, laterAt)
	if err != nil || !changed || !reenabled.Enabled {
		t.Fatalf("explicit post-sync owner enable was not accepted: changed=%v got=%+v err=%v", changed, reenabled, err)
	}
}
