package tools

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"dotway.dev/agent/internal/engine"
)

func startCommand(t *testing.T, unix, windows string, timeoutMS int) (string, string, time.Duration) {
	t.Helper()
	args := map[string]any{"command": unix, "timeout_ms": timeoutMS}
	if runtime.GOOS == "windows" {
		args["command"], args["shell"] = windows, "powershell.exe"
	}
	started := time.Now()
	result, err := startProcess(t.Context(), args)
	took := time.Since(started)
	if err != nil {
		t.Fatal(err)
	}
	pid := resultPID(t, result)
	t.Cleanup(func() { closeSession(t, pid) })
	return extractText(result), result.(map[string]any)["structuredContent"].(map[string]any)["process_state"].(string), took
}

func TestStartProcessWaitsForTheWholeCommand(t *testing.T) {
	text, state, took := startCommand(t,
		"echo first; sleep 0.7; echo last",
		"Write-Output first; Start-Sleep -Milliseconds 700; Write-Output last", 20000)
	if state != "finished" || !strings.Contains(text, "first") || !strings.Contains(text, "last") {
		t.Fatalf("state=%s after %v: %q", state, took, text)
	}
}

func TestStartProcessGivesUpAtTheTimeout(t *testing.T) {
	text, state, took := startCommand(t,
		"echo listening; sleep 30",
		"Write-Output listening; Start-Sleep -Seconds 30", 3000)
	if state != "running" || !strings.Contains(text, "listening") || took < 2900*time.Millisecond || took > 8*time.Second {
		t.Fatalf("state=%s after %v: %q", state, took, text)
	}
}

func TestStartProcessReturnsAtAQuestion(t *testing.T) {
	text, state, took := startCommand(t,
		`printf 'Ok to proceed? (y/n) '; read answer`,
		`[Console]::Out.Write('Ok to proceed? (y/n) '); [Console]::Out.Flush(); $null = [Console]::In.ReadLine()`, 20000)
	if state != "waiting for input" || !strings.Contains(text, "proceed") || took > 15*time.Second {
		t.Fatalf("state=%s after %v: %q", state, took, text)
	}
}

// A line that ends like a prompt is text as long as something follows it.
func TestMarkupIsNotAPrompt(t *testing.T) {
	text, state, took := startCommand(t,
		`echo '<html>'; sleep 0.5; echo '</html>'; sleep 0.5; echo 'total 5 $'`,
		`Write-Output '<html>'; Start-Sleep -Milliseconds 500; Write-Output '</html>'; Start-Sleep -Milliseconds 500; Write-Output 'total 5 $'`, 20000)
	if state != "finished" || !strings.Contains(text, "total 5 $") {
		t.Fatalf("state=%s after %v: %q", state, took, text)
	}
}

func TestLooksBlocked(t *testing.T) {
	for _, text := range []string{
		">>> ", "1\n>>> ", "... ", "user@host:~$ ", "root@host:/# ", "PS C:\\Users\\a> ", "C:\\>", "sqlite> ", "mysql> ", "=> ",
		"\x1b[?2004huser@host:~$ ", "[sudo] password for a: ", "Enter passphrase for key '/a/b': ", "Continue? [y/N] ", "Ok to proceed? (y) (yes/no): ",
		"WARNING: terminal is not fully functional\nPress RETURN to continue ",
	} {
		if !looksBlocked(text) {
			t.Errorf("not seen as a prompt: %q", text)
		}
	}
	for _, text := range []string{
		"", "done\n", "<html>\n", "a > b\n", "price 5 $\n", "user@host:~$ make\n", "password changed\n", "Password: ok\n", "press any key was not needed\nbye\n", "50%",
	} {
		if looksBlocked(text) {
			t.Errorf("seen as a prompt: %q", text)
		}
	}
}

func TestPagersDoNotBlock(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("commands have no terminal here, so nothing starts a pager")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	text, state, took := startCommand(t, `echo "pager=$PAGER git=$GIT_PAGER"; git help -a`, "", 20000)
	if state != "finished" || !strings.Contains(text, "pager=cat git=cat") {
		t.Fatalf("state=%s after %v: %.300q", state, took, text)
	}
}

// A broken connection must not kill a build that runs for minutes. A cancelled
// call must stop its command.
func TestCommandOutlivesTheConnectionButNotACancel(t *testing.T) {
	args := map[string]any{"command": "echo begun; sleep 20", "timeout_ms": 15000}
	if runtime.GOOS == "windows" {
		args["command"], args["shell"] = "Write-Output begun; Start-Sleep -Seconds 20", "powershell.exe"
	}
	for _, lost := range []bool{true, false} {
		known := map[int]bool{}
		procSessions.RLock()
		for pid := range procSessions.m {
			known[pid] = true
		}
		procSessions.RUnlock()
		session, endSession := context.WithCancel(t.Context())
		call, cancelCall := context.WithCancel(engine.WithExecutionMeta(session, engine.ExecutionMeta{SessionDone: session.Done()}))
		var started *processSession
		go func() {
			for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
				procSessions.RLock()
				for pid, s := range procSessions.m {
					if !known[pid] && s.Output.end() > 0 {
						started = s
					}
				}
				procSessions.RUnlock()
				if started != nil {
					break
				}
			}
			if lost {
				endSession()
			} else {
				cancelCall()
			}
		}()
		if _, err := startProcess(call, args); err == nil {
			t.Fatalf("lost=%v: the call did not end early", lost)
		}
		if started == nil {
			t.Fatalf("lost=%v: the command did not start", lost)
		}
		running := true
		select {
		case <-started.Done:
			running = false
		case <-time.After(1500 * time.Millisecond):
		}
		if running != lost {
			t.Errorf("connection lost=%v: command running=%v", lost, running)
		}
		closeSession(t, started.PID)
		cancelCall()
		endSession()
	}
}

func TestFinishedCommandReportsItsExitCodeAndLittleElse(t *testing.T) {
	text, _, _ := startCommand(t, "echo hi", "Write-Output hi", 20000)
	if !strings.HasPrefix(text, "hi\n\nProcess ") || !strings.HasSuffix(text, " is finished (exit 0)") || len(text) > 60 {
		t.Errorf("%q", text)
	}
	text, _, _ = startCommand(t, "exit 3", "exit 3", 20000)
	if !strings.HasPrefix(text, "Process ") || !strings.HasSuffix(text, " is finished (exit 3)") {
		t.Errorf("%q", text)
	}
}

func TestReadCollectsABurst(t *testing.T) {
	args := map[string]any{"command": "sleep 0.3; for i in 1 2 3 4 5 6; do echo line-$i; sleep 0.2; done; sleep 30", "timeout_ms": 100}
	if runtime.GOOS == "windows" {
		args["command"], args["shell"] = "Start-Sleep -Milliseconds 300; 1..6 | ForEach-Object { \"line-$_\"; Start-Sleep -Milliseconds 200 }; Start-Sleep -Seconds 30", "powershell.exe"
	}
	result, err := startProcess(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	pid := resultPID(t, result)
	t.Cleanup(func() { closeSession(t, pid) })
	started := time.Now()
	page, err := readProcessOutput(t.Context(), map[string]any{"pid": pid, "timeout_ms": 20000})
	if err != nil {
		t.Fatal(err)
	}
	if text := extractText(result) + extractText(page); !strings.Contains(text, "line-1") || !strings.Contains(text, "line-6") || time.Since(started) > 12*time.Second {
		t.Fatalf("after %v: %q", time.Since(started), text)
	}
	// Without a wait it answers at once, as before.
	started = time.Now()
	if _, err = readProcessOutput(t.Context(), map[string]any{"pid": pid}); err != nil || time.Since(started) > 500*time.Millisecond {
		t.Fatalf("%v %v", err, time.Since(started))
	}
}
