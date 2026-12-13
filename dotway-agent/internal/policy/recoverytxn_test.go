package policy

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// T069-02/05/06: serialized, generation-bound, crash-consistent recovery with
// verified file handles and minimal audit outcomes. Synthetic files only.

func applyReviewed(t *testing.T, path string) (RecoveryResult, error) {
	t.Helper()
	plan := PlanConfigRecovery(path)
	return ApplyConfigRecovery(RecoveryRequest{ConfigPath: path, AuditPath: filepath.Join(filepath.Dir(path), "audit.jsonl"), PlanID: plan.ID, Now: recoveryNow})
}

func applyWithPlan(path, planID string) (RecoveryResult, error) {
	return ApplyConfigRecovery(RecoveryRequest{ConfigPath: path, AuditPath: filepath.Join(filepath.Dir(path), "audit.jsonl"), PlanID: planID, Now: recoveryNow})
}

// corruptFixture commits a restrictive policy (and its snapshot) through the
// normal save path, then corrupts the live file.
func corruptFixture(t *testing.T) (dir, path string, good lastGoodEnvelope, corrupt []byte) {
	t.Helper()
	dir, path = restrictiveFixture(t)
	good = readLastGoodFixture(t, path)
	corrupt = []byte(`{"allowedDirectories": [`)
	if err := os.WriteFile(path, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, path, good, corrupt
}

func assertNoQuarantine(t *testing.T, path string) {
	t.Helper()
	if matches, _ := filepath.Glob(path + ".invalid-*"); len(matches) != 0 {
		t.Fatalf("quarantine copy left behind: %v", matches)
	}
}

var legitimateConfig = []byte(`{"configVersion":1,"blockedCommands":["reboot"],"allowedDirectories":[]}` + "\n")

func TestRecoveryApplyRequiresTheReviewedPlan(t *testing.T) {
	dir, path, _, corrupt := corruptFixture(t)
	res, err := applyWithPlan(path, "")
	if err == nil || res.Outcome != "refused" || res.Restored {
		t.Fatalf("apply without a reviewed plan: %+v err=%v", res, err)
	}
	res, err = applyWithPlan(path, "0123456789abcdef")
	if err == nil || res.Outcome != "conflict" {
		t.Fatalf("apply with a foreign plan: %+v err=%v", res, err)
	}
	if !bytes.Equal(readBytes(t, path), corrupt) {
		t.Fatal("a refused recovery changed the config")
	}
	assertNoQuarantine(t, path)
	assertNoRecoveryTemps(t, dir)
}

func TestRecoveryRefusesWhenConfigChangedSinceReview(t *testing.T) {
	dir, path, _, _ := corruptFixture(t)
	plan := PlanConfigRecovery(path)
	if err := os.WriteFile(path, legitimateConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := applyWithPlan(path, plan.ID)
	if err == nil || res.Outcome != "conflict" {
		t.Fatalf("recovery over a newer legitimate save: %+v err=%v", res, err)
	}
	if !bytes.Equal(readBytes(t, path), legitimateConfig) {
		t.Fatal("recovery replaced a legitimate save made after review")
	}
	assertNoQuarantine(t, path)
	assertNoRecoveryTemps(t, dir)
}

func TestRecoveryRefusesWhenSnapshotChangedSinceReview(t *testing.T) {
	_, path, _, corrupt := corruptFixture(t)
	plan := PlanConfigRecovery(path)
	writeLastGoodForTest(t, path, `{"configVersion":1,"blockedCommands":[],"allowedDirectories":[]}`)
	res, err := applyWithPlan(path, plan.ID)
	if err == nil || res.Outcome != "conflict" || !bytes.Equal(readBytes(t, path), corrupt) {
		t.Fatalf("recovery used a snapshot that changed after review: %+v err=%v", res, err)
	}
}

func TestRecoveryRevalidatesCurrentConfigAtCommit(t *testing.T) {
	dir, path, _, _ := corruptFixture(t)
	plan := PlanConfigRecovery(path)
	recoveryFault = func(stage string) error {
		if stage == "before-commit" {
			return os.WriteFile(path, legitimateConfig, 0o600)
		}
		return nil
	}
	defer func() { recoveryFault = nil }()
	res, err := applyWithPlan(path, plan.ID)
	if err == nil || res.Outcome != "conflict" {
		t.Fatalf("commit did not revalidate the current config: %+v err=%v", res, err)
	}
	if !bytes.Equal(readBytes(t, path), legitimateConfig) {
		t.Fatal("recovery replaced a file written during the transaction")
	}
	assertNoQuarantine(t, path)
	assertNoRecoveryTemps(t, dir)
}

func TestManagerSaveRefusesWhenConfigChangedOnDisk(t *testing.T) {
	_, path := restrictiveFixture(t)
	m, err := openAt(t, path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, legitimateConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	err = m.Set("fileReadLineLimit", 20)
	if err == nil || !strings.Contains(err.Error(), "changed on disk") {
		t.Fatalf("save over an external change: %v", err)
	}
	if !bytes.Equal(readBytes(t, path), legitimateConfig) {
		t.Fatal("a stale in-memory policy overwrote the newer file")
	}
	if got := m.Config().FileReadLineLimit; got == 20 {
		t.Fatal("refused save changed the in-memory policy")
	}
}

func TestConfigWritersAreSerializedAcrossProcesses(t *testing.T) {
	old := configLockTimeout
	configLockTimeout = 300 * time.Millisecond
	defer func() { configLockTimeout = old }()

	_, corruptPath, _, corrupt := corruptFixture(t)
	plan := PlanConfigRecovery(corruptPath)
	holder := startPolicyHelper(t, "lock", "LOCKED", "DOTWAY_HELPER_CONFIG="+corruptPath)
	res, err := applyWithPlan(corruptPath, plan.ID)
	if err == nil || res.Outcome != "conflict" || !strings.Contains(err.Error(), "another Dotway process") {
		t.Fatalf("recovery ran while another process held the config lock: %+v err=%v", res, err)
	}
	if !bytes.Equal(readBytes(t, corruptPath), corrupt) {
		t.Fatal("recovery changed the config while locked out")
	}
	holder.stop()
	if res, err = applyWithPlan(corruptPath, plan.ID); err != nil || !res.Restored {
		t.Fatalf("recovery after the lock was released: %+v err=%v", res, err)
	}

	_, path := restrictiveFixture(t)
	m, err := openAt(t, path)
	if err != nil {
		t.Fatal(err)
	}
	before := readBytes(t, path)
	holder = startPolicyHelper(t, "lock", "LOCKED", "DOTWAY_HELPER_CONFIG="+path)
	if err = m.Set("fileReadLineLimit", 20); err == nil || !strings.Contains(err.Error(), "another Dotway process") {
		t.Fatalf("save ran while another process held the config lock: %v", err)
	}
	if !bytes.Equal(before, readBytes(t, path)) {
		t.Fatal("locked-out save changed the config")
	}
	holder.stop()
	if err = m.Set("fileReadLineLimit", 20); err != nil {
		t.Fatalf("save after the lock was released: %v", err)
	}
}

func TestSnapshotIsTakenOnlyAfterPolicyApplies(t *testing.T) {
	dir, path := restrictiveFixture(t)
	before := readLastGoodFixture(t, path)
	missing := filepath.Join(dir, "synthetic-missing-directory")
	doc := fmt.Sprintf(`{"configVersion":1,"blockedCommands":["sudo"],"allowedDirectories":[%q]}`, missing)
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openAt(t, path); err == nil {
		t.Fatal("a policy with an unopenable allowed directory started")
	}
	if after := readLastGoodFixture(t, path); after.SHA256 != before.SHA256 {
		t.Fatal("a policy that never applied replaced the last-known-good snapshot")
	}
}

func TestStaleSnapshotIsRecordedAndBlocksRecovery(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	m, err := Open(path, filepath.Join(dir, "audit.jsonl")) // snapshot: unrestricted defaults
	if err != nil {
		t.Fatal(err)
	}
	lastGoodWriteFault = func() error { return errors.New("synthetic snapshot failure") }
	err = m.Set("allowedDirectories", []string{t.TempDir()}) // tighter policy; snapshot refresh fails
	lastGoodWriteFault = nil
	m.Close()
	if err != nil {
		t.Fatalf("a snapshot failure blocked the save: %v", err)
	}
	if plan := PlanConfigRecovery(path); !plan.LastGood.Stale {
		t.Fatalf("stale snapshot not recorded: %+v", plan.LastGood)
	}
	corrupt := []byte(`{"allowedDirectories": [`)
	if err = os.WriteFile(path, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	plan := PlanConfigRecovery(path)
	if plan.Action != "blocked" || plan.ReasonCode != "last_good_stale" {
		t.Fatalf("an older, more permissive snapshot was offered: %+v", plan)
	}
	if res, err := applyWithPlan(path, plan.ID); err == nil || res.Restored {
		t.Fatalf("stale snapshot restored: %+v", res)
	}
	if !bytes.Equal(readBytes(t, path), corrupt) {
		t.Fatal("blocked recovery changed the config")
	}
}

func TestSuccessfulRefreshClearsStaleRecord(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	m, err := Open(path, filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lastGoodWriteFault = func() error { return errors.New("synthetic snapshot failure") }
	err = m.Set("allowedDirectories", []string{t.TempDir()})
	lastGoodWriteFault = nil
	m.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = openAt(t, path); err != nil {
		t.Fatal(err)
	}
	plan := PlanConfigRecovery(path)
	if plan.LastGood.Stale || plan.LastGood.SHA256 != sha(readBytes(t, path)) {
		t.Fatalf("refresh did not restore freshness: %+v", plan.LastGood)
	}
	if _, statErr := os.Stat(lastGoodStalePath(path)); !os.IsNotExist(statErr) {
		t.Fatal("stale record survived a successful refresh")
	}
}

var hardKillStages = []string{"after-lock", "after-quarantine", "after-temp", "before-commit", "after-commit"}

func TestRecoveryHardTerminationIsCrashConsistent(t *testing.T) {
	for _, stage := range hardKillStages {
		t.Run(stage, func(t *testing.T) {
			_, path, good, corrupt := corruptFixture(t)
			plan := PlanConfigRecovery(path)
			helper := startPolicyHelper(t, "recover", "BLOCKED "+stage,
				"DOTWAY_HELPER_CONFIG="+path, "DOTWAY_HELPER_PLAN="+plan.ID, "DOTWAY_HELPER_BLOCK="+stage)
			helper.stop() // SIGKILL on POSIX, TerminateProcess on Windows
			got := readBytes(t, path)
			committed := stage == "after-commit"
			switch {
			case committed && string(got) != good.Config:
				t.Fatalf("killed after commit but the restored config is not in place: %q", got)
			case !committed && !bytes.Equal(got, corrupt):
				t.Fatalf("killed before commit but the config changed: %q", got)
			}
			if !committed {
				// The lock died with the process; a fresh review completes.
				if res, err := applyReviewed(t, path); err != nil || !res.Restored {
					t.Fatalf("recovery after a hard kill: %+v err=%v", res, err)
				}
			}
			m, err := openAt(t, path)
			if err != nil || len(m.Config().AllowedDirectories) != 1 {
				t.Fatalf("store not usable after a hard kill: %v", err)
			}
		})
	}
}

func TestRecoveryOutcomesAreAuditedWithoutPrimaryConfig(t *testing.T) {
	dir, path, good, _ := corruptFixture(t)
	audit := filepath.Join(dir, "audit.jsonl")
	if _, err := applyWithPlan(path, "deadbeefdeadbeef"); err == nil {
		t.Fatal("foreign plan accepted")
	}
	if res, err := applyReviewed(t, path); err != nil || !res.Restored {
		t.Fatalf("restore: %+v err=%v", res, err)
	}
	page, err := ReadActivity(audit, ActivityQuery{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	outcomes := map[string]string{}
	for _, rec := range page.Records {
		if rec.Event == "config.recover" {
			reason, _ := rec.Details["reason"].(string)
			outcomes[rec.Outcome] = reason
		}
	}
	if outcomes["conflict"] != "plan_mismatch" || outcomes["restored"] != "invalid_config" {
		t.Fatalf("recovery outcomes not audited: %v", outcomes)
	}
	raw := string(readBytes(t, audit))
	if strings.Contains(raw, dir) || strings.Contains(raw, good.SHA256) {
		t.Fatal("recovery audit records expose paths or snapshot fingerprints")
	}
}

// T069-05: inspection and read use one pinned handle with the bound enforced
// on the opened file.
func TestVerifiedReadRefusesSnapshotSwappedAfterInspection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink fixture requires POSIX")
	}
	_, path := restrictiveFixture(t)
	other := filepath.Join(t.TempDir(), "config.json")
	writeLastGoodForTest(t, other, `{"configVersion":1,"blockedCommands":[],"allowedDirectories":[]}`)
	target := LastGoodPath(path)
	verifiedOpenHook = func(p string) {
		if p == target {
			_ = os.Remove(target)
			_ = os.Link(LastGoodPath(other), target)
		}
	}
	defer func() { verifiedOpenHook = nil }()
	if _, _, info := readLastGood(path); info.Valid || !strings.Contains(info.Problem, "changed") {
		t.Fatalf("snapshot swapped between inspection and open was accepted: %+v", info)
	}
}

func TestVerifiedReadBoundsTheOpenedSnapshot(t *testing.T) {
	_, path := restrictiveFixture(t)
	target := LastGoodPath(path)
	verifiedOpenHook = func(p string) {
		if p == target {
			f, _ := os.OpenFile(target, os.O_APPEND|os.O_WRONLY, 0)
			_, _ = f.Write(bytes.Repeat([]byte(" "), lastGoodMaxBytes+1))
			_ = f.Close()
		}
	}
	defer func() { verifiedOpenHook = nil }()
	if _, _, info := readLastGood(path); info.Valid || !strings.Contains(info.Problem, "size limit") {
		t.Fatalf("snapshot grown after inspection was read unbounded: %+v", info)
	}
}

func TestActivityReaderRefusesAuditFileSwappedAfterInspection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink fixture requires POSIX")
	}
	dir := t.TempDir()
	audit := filepath.Join(dir, "audit.jsonl")
	line := `{"at":"2026-12-03T00:00:00Z","event":"%s","outcome":"allowed"}` + "\n"
	if err := os.WriteFile(audit, []byte(fmt.Sprintf(line, "tool.call")), 0o600); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(t.TempDir(), "other.jsonl")
	if err := os.WriteFile(elsewhere, []byte(fmt.Sprintf(line, "swapped.private")), 0o600); err != nil {
		t.Fatal(err)
	}
	verifiedOpenHook = func(p string) {
		if p == audit {
			_ = os.Remove(audit)
			_ = os.Symlink(elsewhere, audit)
		}
	}
	defer func() { verifiedOpenHook = nil }()
	page, err := ReadActivity(audit, ActivityQuery{})
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range page.Records {
		if rec.Event == "swapped.private" {
			t.Fatal("activity followed an audit file swapped after inspection")
		}
	}
	if page.IgnoredFiles != 1 {
		t.Fatalf("swapped audit file not ignored: %+v", page)
	}
}

// ---- helper process ----

type policyHelper struct {
	t   *testing.T
	cmd *exec.Cmd
}

func (h *policyHelper) stop() {
	if h.cmd.ProcessState == nil {
		_ = h.cmd.Process.Kill()
		_ = h.cmd.Wait()
	}
}

// startPolicyHelper re-executes this test binary as a separate process and
// waits until it prints marker.
func startPolicyHelper(t *testing.T, mode, marker string, env ...string) *policyHelper {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestPolicyHelperProcess$", "-test.count=1")
	cmd.Env = append(append(os.Environ(), "DOTWAY_POLICY_HELPER="+mode), env...)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	h := &policyHelper{t: t, cmd: cmd}
	t.Cleanup(h.stop)
	found := make(chan bool, 1)
	go func() {
		scanner := bufio.NewScanner(out)
		for scanner.Scan() {
			if strings.TrimSpace(scanner.Text()) == marker {
				found <- true
				return
			}
		}
		found <- false
	}()
	select {
	case ok := <-found:
		if !ok {
			t.Fatalf("helper %s exited before %q", mode, marker)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("helper %s did not reach %q", mode, marker)
	}
	return h
}

func TestPolicyHelperProcess(t *testing.T) {
	mode := os.Getenv("DOTWAY_POLICY_HELPER")
	if mode == "" {
		return
	}
	path := os.Getenv("DOTWAY_HELPER_CONFIG")
	switch mode {
	case "lock":
		unlock, err := lockConfigFile(path)
		if err != nil {
			fmt.Println("LOCK-FAILED", err)
			os.Exit(2)
		}
		defer unlock()
		fmt.Println("LOCKED")
		blockUntilKilled()
	case "agent":
		// A running Agent: it loads and applies the policy, then saves on
		// command, exactly as set_config_value would.
		m, err := Open(path, filepath.Join(filepath.Dir(path), "audit.jsonl"))
		if err != nil {
			fmt.Println("OPEN-FAILED", err)
			os.Exit(2)
		}
		fmt.Println("READY")
		limit := 70
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			if scanner.Text() != "set" {
				break
			}
			limit++
			if err := m.Set("fileReadLineLimit", limit); err != nil {
				fmt.Println("SET-ERR", err)
			} else {
				fmt.Println("SET-OK")
			}
		}
		m.Close()
		os.Exit(0)
	case "save":
		// A running Agent saving a policy change, stopped at a named stage.
		stage := os.Getenv("DOTWAY_HELPER_BLOCK")
		saveHook = func(s string) {
			if s == stage {
				fmt.Println("BLOCKED " + s)
				blockUntilKilled()
			}
		}
		m, err := Open(path, filepath.Join(filepath.Dir(path), "audit.jsonl"))
		if err != nil {
			fmt.Println("OPEN-FAILED", err)
			os.Exit(2)
		}
		err = m.Set("fileReadLineLimit", 4321)
		fmt.Println("DONE", err)
		os.Exit(3)
	case "recover":
		stage := os.Getenv("DOTWAY_HELPER_BLOCK")
		recoveryFault = func(s string) error {
			if s == stage {
				fmt.Println("BLOCKED " + s)
				blockUntilKilled()
			}
			return nil
		}
		_, err := ApplyConfigRecovery(RecoveryRequest{ConfigPath: path, PlanID: os.Getenv("DOTWAY_HELPER_PLAN"), Now: recoveryNow})
		fmt.Println("DONE", err)
		os.Exit(3)
	}
}

// blockUntilKilled parks the helper with a live timer: a bare select{} would
// let the runtime's deadlock detector exit the process (and drop the lock)
// before the parent kills it.
func blockUntilKilled() {
	for {
		time.Sleep(time.Hour)
	}
}

// directory_synced reports a real flush only; Windows cannot flush directory
// handles, so it reports false there instead of claiming durability.
func TestRecoveryReportsDirectoryFlushHonestly(t *testing.T) {
	_, path, _, _ := corruptFixture(t)
	res, err := applyReviewed(t, path)
	if err != nil || !res.Restored {
		t.Fatalf("restore: %+v err=%v", res, err)
	}
	if want := runtime.GOOS != "windows"; res.DirectorySynced != want {
		t.Fatalf("directory_synced=%v on %s, want %v", res.DirectorySynced, runtime.GOOS, want)
	}
	if ignoreUnsupportedSync(errDirSyncUnsupported) != nil || ignoreUnsupportedSync(errTooLarge) == nil {
		t.Fatal("unsupported flush must not fail a write, while real failures must")
	}
}

// T069-02 (checklist): an already-running Agent process across a recovery and
// a concurrent legitimate writer, using local fixture processes only.
func TestRunningAgentProcessAcrossRecoveryAndConcurrentWriter(t *testing.T) {
	_, path := restrictiveFixture(t)
	accepted := readBytes(t, path)
	agent := startAgentHelper(t, path)
	// The file is damaged while the Agent runs, then explicitly recovered: the
	// snapshot is the generation the Agent accepted, so its next save is safe.
	if err := os.WriteFile(path, []byte(`{"allowedDirectories": [`), 0o600); err != nil {
		t.Fatal(err)
	}
	if res, err := applyReviewed(t, path); err != nil || !res.Restored || !bytes.Equal(readBytes(t, path), accepted) {
		t.Fatalf("recovery under a running Agent: %+v err=%v", res, err)
	}
	if got := agent.send(t, "set"); got != "SET-OK" {
		t.Fatalf("running Agent could not save over its own restored generation: %s", got)
	}
	saved := readBytes(t, path)
	if _, _, info := readLastGood(path); !info.Valid || info.SHA256 != sha(saved) {
		t.Fatalf("snapshot does not represent the accepted save: %+v", info)
	}
	// Another legitimate writer advances the file; the running Agent's stale
	// policy must not replace it.
	if err := os.WriteFile(path, legitimateConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := agent.send(t, "set"); !strings.HasPrefix(got, "SET-ERR") || !strings.Contains(got, "changed on disk") {
		t.Fatalf("running Agent overwrote a later legitimate write: %s", got)
	}
	if !bytes.Equal(readBytes(t, path), legitimateConfig) {
		t.Fatal("the later legitimate write did not survive")
	}
}

type agentHelper struct {
	cmd   *exec.Cmd
	in    io.WriteCloser
	lines chan string
}

func startAgentHelper(t *testing.T, path string) *agentHelper {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestPolicyHelperProcess$", "-test.count=1")
	cmd.Env = append(os.Environ(), "DOTWAY_POLICY_HELPER=agent", "DOTWAY_HELPER_CONFIG="+path)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	h := &agentHelper{cmd: cmd, in: in, lines: make(chan string, 16)}
	t.Cleanup(func() {
		_ = in.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	go func() {
		scanner := bufio.NewScanner(out)
		for scanner.Scan() {
			h.lines <- strings.TrimSpace(scanner.Text())
		}
		close(h.lines)
	}()
	if got := h.next(t); got != "READY" {
		t.Fatalf("agent helper did not start: %s", got)
	}
	return h
}

func (h *agentHelper) next(t *testing.T) string {
	t.Helper()
	for {
		select {
		case line, ok := <-h.lines:
			if !ok {
				t.Fatal("agent helper exited")
			}
			if line == "READY" || strings.HasPrefix(line, "SET-") || strings.HasPrefix(line, "OPEN-FAILED") {
				return line
			}
		case <-time.After(20 * time.Second):
			t.Fatal("agent helper did not answer")
		}
	}
}

func (h *agentHelper) send(t *testing.T, command string) string {
	t.Helper()
	if _, err := fmt.Fprintln(h.in, command); err != nil {
		t.Fatal(err)
	}
	return h.next(t)
}

func TestMissingConfigWithStaleOnlyFailsClosed(t *testing.T) {
	root := t.TempDir()
	doc := fmt.Sprintf(`{"configVersion":1,"blockedCommands":["sudo"],"allowedDirectories":[%q]}`, root)
	_, path := writeConfigFixture(t, doc)
	lastGoodWriteFault = func() error { return errors.New("synthetic snapshot write failure") }
	t.Cleanup(func() { lastGoodWriteFault = nil })
	m, err := openAt(t, path)
	if err != nil || m == nil || len(m.Config().AllowedDirectories) != 1 {
		t.Fatalf("load with a recorded stale generation: %v", err)
	}
	_ = m.Close()
	if _, err := os.Lstat(LastGoodPath(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fixture must have no snapshot: %v", err)
	}
	markerPath := lastGoodStalePath(path)
	marker := readBytes(t, markerPath)
	if !staleRecordNames(path, sha(readBytes(t, path))) {
		t.Fatal("fixture must have a stale marker for the restrictive primary")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if m, err := openAt(t, path); m != nil || err == nil || !strings.Contains(err.Error(), "not reset") {
		t.Fatalf("missing primary with stale-only recovery state did not fail closed: %v", err)
	}
	if plan := PlanConfigRecovery(path); plan.Action != "blocked" || plan.ReasonCode != "last_good_stale" {
		t.Fatalf("stale-only recovery was not reported as blocked: %+v", plan)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing primary was recreated: %v", err)
	}
	if !bytes.Equal(marker, readBytes(t, markerPath)) {
		t.Fatal("startup modified the stale marker")
	}
}

func TestOpenRefusesUnrecordedConfigGeneration(t *testing.T) {
	dir, path := restrictiveFixture(t)
	snapshotPath := LastGoodPath(path)
	previous := readBytes(t, snapshotPath)
	root := t.TempDir()
	current := []byte(fmt.Sprintf(`{"configVersion":1,"blockedCommands":["sudo","halt"],"allowedDirectories":[%q]}`, root))
	if err := os.WriteFile(path, current, 0o600); err != nil {
		t.Fatal(err)
	}
	lastGoodWriteFault = func() error { return errors.New("synthetic snapshot write failure") }
	staleRecordWriteFault = func() error { return errors.New("synthetic stale marker write failure") }
	t.Cleanup(func() { lastGoodWriteFault, staleRecordWriteFault = nil, nil })
	if m, err := openAt(t, path); m != nil || err == nil || !strings.Contains(err.Error(), "could not record last-known-good recovery state") {
		t.Fatalf("unrecorded generation did not fail closed: %v", err)
	}
	if !bytes.Equal(current, readBytes(t, path)) || !bytes.Equal(previous, readBytes(t, snapshotPath)) {
		t.Fatal("refused startup changed primary or snapshot bytes")
	}
	assertNoRecoveryTemps(t, dir)

	lastGoodWriteFault, staleRecordWriteFault = nil, nil
	m, err := openAt(t, path)
	if err != nil {
		t.Fatal(err)
	}
	if allowed := m.Config().AllowedDirectories; len(allowed) != 1 || allowed[0] != root {
		t.Fatal("successful retry did not preserve the restrictive policy")
	}
	if snapshot := readLastGoodFixture(t, path); snapshot.SHA256 != sha(current) {
		t.Fatal("successful retry did not record the current generation")
	}
}

func TestLoadSnapshotRefusesChangedConfigGeneration(t *testing.T) {
	dir, path := restrictiveFixture(t)
	previous := readBytes(t, LastGoodPath(path))
	m := &Manager{configPath: path, auditPath: filepath.Join(dir, "audit.jsonl")}
	t.Cleanup(func() { m.Close() })
	if err := m.load(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, legitimateConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.recordLoadedSnapshot(m.loadedRaw); err == nil || !strings.Contains(err.Error(), "changed or could not be re-read") {
		t.Fatalf("changed generation did not fail closed: %v", err)
	}
	if !bytes.Equal(legitimateConfig, readBytes(t, path)) || !bytes.Equal(previous, readBytes(t, LastGoodPath(path))) {
		t.Fatal("refused snapshot altered the current primary or previous snapshot")
	}
}
