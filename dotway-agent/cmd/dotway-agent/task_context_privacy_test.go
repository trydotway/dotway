package main

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dotway.dev/agent/internal/policy"
	"dotway.dev/agent/internal/remote"
	"dotway.dev/agent/internal/tools"
)

// A title and its task ID must not reach any file that the Agent writes. The
// audit log keeps only counters and the reason for removal.
func TestSpec009TaskTitleNeverReachesDisk(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("isolated Linux configuration directory")
	}
	const child = "DOTWAY_TEST_TASK_TITLE_CHILD"
	const title, task = "Zebra quarterly wording", "task-id-zebra-7781"
	if os.Getenv(child) == "" {
		home := t.TempDir()
		c := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSpec009TaskTitleNeverReachesDisk$")
		c.Env = append(os.Environ(), child+"=1", "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, "config"), "XDG_STATE_HOME="+filepath.Join(home, "state"))
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		if bytes.Contains(out, []byte(title)) || bytes.Contains(out, []byte(task)) {
			t.Fatal("title written to process output")
		}
		files, events := 0, 0
		err = filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			raw, err := os.ReadFile(path)
			files++
			events += strings.Count(string(raw), policy.TaskContextEvent)
			if bytes.Contains(raw, []byte(title)) || bytes.Contains(raw, []byte(task)) {
				t.Errorf("title or task ID stored in %s", filepath.Base(path))
			}
			return err
		})
		if err != nil || files == 0 || events != 2 {
			t.Fatalf("files=%d events=%d err=%v", files, events, err)
		}
		return
	}
	registry := tools.NewTaskContextRegistry()
	cfg := remoteConfigWithTaskContext(commonOptions{}, t.TempDir(), registry)
	in := remote.TaskContextUpdate{Actor: "owner", DeviceID: "pc", SessionID: "s", Operation: "set", TaskID: task, Revision: 4, DisplayTitle: title}
	for _, reason := range []string{"agent_session_disconnected", "local_stop"} {
		if _, err := cfg.ApplyTaskContext(t.Context(), in); err != nil {
			t.Fatal(err)
		}
		cfg.RetireTaskContext(reason)
		cfg.RetireTaskContext(reason) // nothing left to report
		in.Revision++
	}
	time.Sleep(300 * time.Millisecond) // the audit records are written in the background
}
