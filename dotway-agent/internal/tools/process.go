package tools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"dotway.dev/agent/internal/engine"
	"dotway.dev/agent/internal/policy"
	ptylib "github.com/aymanbagabas/go-pty"
)

const maxActiveSessions = 32
const maxRetainedSessions = 128
const sessionRetention = 5 * time.Minute

type sessionBackend interface {
	io.ReadWriteCloser
	Wait() error
	Resize(int, int) error
	Terminate() error
}
type localBackend struct {
	ptylib.Pty
	cmd      *ptylib.Cmd
	stream   io.ReadWriteCloser
	once     sync.Once
	closeErr error
}

func (b *localBackend) Read(p []byte) (int, error)  { return b.stream.Read(p) }
func (b *localBackend) Write(p []byte) (int, error) { return b.stream.Write(p) }
func (b *localBackend) Wait() error                 { return b.cmd.Wait() }
func (b *localBackend) Close() error {
	b.once.Do(func() { _ = b.stream.Close(); b.closeErr = b.Pty.Close() })
	return b.closeErr
}
func (b *localBackend) Terminate() error { return terminateProcessTree(b.cmd.Process.Pid) }

type processSession struct {
	PID               int
	Backend           sessionBackend
	Output            *sessionBuffer
	Started           time.Time
	Done              chan struct{}
	Err               error
	Cursor            int64
	Finished          bool
	Ended             time.Time
	Shell             string
	EnforceShellInput bool
	mu                sync.Mutex
	inputMu           contextGate
	readMu            contextGate
	termOnce          sync.Once
	termErr           error
}

var procSessions = struct {
	sync.RWMutex
	m        map[int]*processSession
	starting int
}{m: map[int]*processSession{}}
var ansiRE = regexp.MustCompile("\x1b(?:\\[[0-?]*[ -/]*[@-~]|[=>]|[()][0-9A-Za-z])")

// A prompt is what stands at the very end of the output, with no line break
// after it. A finished line that ends in ">" or "$" is only text.
var promptRE = regexp.MustCompile(`(?:^|[\r\n])(?:>>> ?|\.\.\. ?|[^\r\n]{0,160}[$#>] ?)\z`)

// Questions that a program asks before it goes on.
var questionRE = regexp.MustCompile(`(?i)(?:(?:password|passphrase|passcode)[^\r\n]{0,120}: ?|[\[(](?:y/n|yes/no)[^\r\n]{0,24}[\])] ?[:?]? ?|press (?:return|enter|any key)[^\r\n]{0,60})\z`)

// startQuiet is how long the output has to rest before something that looks
// like a prompt counts as one. A pipe may stop for a moment in the middle of a
// line; a question to the user stays.
const (
	startQuiet    = 120 * time.Millisecond
	interactQuiet = 5 * time.Millisecond
)

// Nobody can turn the pages of a pager here: "git log" or "systemctl status"
// would wait for a key until the call ends.
var noPager = []string{"PAGER=cat", "GIT_PAGER=cat"}

func registerProcess(r *engine.Registry) {
	_ = r.Register("start_process", startProcess)
	_ = r.Register("read_process_output", readProcessOutput)
	_ = r.Register("interact_with_process", interactWithProcess)
	_ = r.Register("force_terminate", forceTerminate)
	_ = r.Register("list_sessions", listSessions)
	_ = r.Register("list_processes", listProcesses)
	_ = r.Register("kill_process", killProcess)
}
func interactiveShellCommand(command string) bool {
	fields := strings.Fields(strings.TrimSpace(command))
	if len(fields) == 0 {
		return false
	}
	name := strings.ToLower(filepathBase(fields[0]))
	for _, ext := range []string{".exe", ".cmd", ".bat", ".com", ".ps1"} {
		name = strings.TrimSuffix(name, ext)
	}
	switch name {
	case "bash", "sh", "dash", "ksh", "zsh", "fish", "powershell", "pwsh", "cmd":
		return true
	default:
		return false
	}
}

func shellSpec(command, shell string) (string, []string, error) {
	mgr, err := policy.Global()
	if err != nil {
		return "", nil, err
	}
	if shell == "" {
		shell = mgr.Config().DefaultShell
	}
	if runtime.GOOS == "windows" {
		base := strings.ToLower(filepathBase(shell))
		if strings.Contains(base, "powershell") || strings.Contains(base, "pwsh") {
			return shell, []string{"-NoProfile", "-Command", command}, nil
		}
		return shell, []string{"/C", command}, nil
	}
	// No login shell: login scripts may introduce nondeterministic startup latency.
	return shell, []string{"-c", command}, nil
}
func reserveSession() error {
	procSessions.Lock()
	defer procSessions.Unlock()
	active := procSessions.starting
	for pid, s := range procSessions.m {
		s.mu.Lock()
		finished, ended := s.Finished, s.Ended
		s.mu.Unlock()
		if !finished {
			active++
		} else if time.Since(ended) > sessionRetention {
			delete(procSessions.m, pid)
		}
	}
	if active >= maxActiveSessions {
		return fmt.Errorf("active session limit %d reached", maxActiveSessions)
	}
	for len(procSessions.m) >= maxRetainedSessions {
		var oldest *processSession
		for _, s := range procSessions.m {
			s.mu.Lock()
			finished := s.Finished
			s.mu.Unlock()
			if finished && (oldest == nil || s.Started.Before(oldest.Started)) {
				oldest = s
			}
		}
		if oldest == nil {
			return fmt.Errorf("session retention capacity reached")
		}
		delete(procSessions.m, oldest.PID)
	}
	procSessions.starting++
	return nil
}
func releaseReservation() { procSessions.Lock(); procSessions.starting--; procSessions.Unlock() }
func attachSession(pid int, b sessionBackend, shell string, enforceShellInput bool) *processSession {
	s := &processSession{PID: pid, Backend: b, Output: newSessionBuffer(), Started: time.Now(), Done: make(chan struct{}), Shell: shell, EnforceShellInput: enforceShellInput}
	procSessions.Lock()
	procSessions.m[pid] = s
	procSessions.Unlock()
	outputDone := make(chan struct{})
	go func() { _, _ = io.Copy(s.Output, b); close(outputDone) }()
	go func() {
		err := b.Wait()
		// Once the command has exited, close its transport to release a reader
		// retained by ConPTY or a descendant. Do not call Terminate here: on
		// Windows, taskkill /T against an already-exited ConPTY client can tear
		// down the long-lived Agent process that owns the pseudo console.
		select {
		case <-outputDone:
		case <-time.After(250 * time.Millisecond):
			_ = b.Close()
			<-outputDone
		}
		_ = b.Close()
		s.mu.Lock()
		s.Err = err
		s.Finished = true
		s.Ended = time.Now()
		s.mu.Unlock()
		close(s.Done)
	}()
	return s
}
func startProcess(ctx context.Context, args map[string]any) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	command, err := strArg(args, "command")
	if err != nil {
		return nil, err
	}
	mgr, err := policy.Global()
	if err != nil {
		return nil, err
	}
	requestedShell := optString(args, "shell", "")
	if requestedShell != "" && requestedShell != "ssh" && strings.HasPrefix(strings.ToLower(strings.TrimSpace(command)), "ssh ") {
		shellName := strings.ToLower(filepathBase(requestedShell))
		if strings.Contains(shellName, "powershell") || strings.Contains(shellName, "pwsh") ||
			shellName == "cmd" || shellName == "cmd.exe" || shellName == "zsh" || shellName == "fish" {
			return nil, fmt.Errorf("%q is unsupported in restricted mode for native SSH routing", requestedShell)
		}
	}
	if requestedShell == "ssh" {
		// No local shell interprets the invocation. The native transport uses
		// the existing POSIX command policy and authenticated SSH session.
		if err := mgr.CheckCommand(command); err != nil {
			return nil, err
		}
		result, handled, err := nativeSSH(ctx, command)
		if !handled {
			return nil, fmt.Errorf("shell ssh requires a direct ssh invocation")
		}
		return result, err
	}
	name, shellArgs, err := shellSpec(command, requestedShell)
	if err != nil {
		return nil, err
	}
	if err = mgr.CheckCommandForShell(command, name); err != nil {
		return nil, err
	}
	if result, handled, sshErr := nativeSSH(ctx, command); handled {
		return result, sshErr
	}
	if err = reserveSession(); err != nil {
		return nil, err
	}
	defer releaseReservation()
	var backend sessionBackend
	var pid int
	if runtime.GOOS == "windows" {
		pipe, pipeErr := startPipeBackend(name, shellArgs, append(policy.ChildEnv(os.Environ()), noPager...))
		if pipeErr != nil {
			return nil, pipeErr
		}
		backend, pid = pipe, pipe.cmd.Process.Pid
	} else {
		pt, ptyErr := ptylib.New()
		if ptyErr != nil {
			return nil, fmt.Errorf("create PTY: %w", ptyErr)
		}
		if ptyErr = pt.Resize(120, 40); ptyErr != nil {
			_ = pt.Close()
			return nil, ptyErr
		}
		stream, streamErr := newPTYStream(pt)
		if streamErr != nil {
			_ = pt.Close()
			return nil, streamErr
		}
		cmd := pt.Command(name, shellArgs...)
		cmd.Env = append(policy.ChildEnv(os.Environ()), noPager...)
		if ptyErr = cmd.Start(); ptyErr != nil {
			_ = stream.Close()
			_ = pt.Close()
			return nil, ptyErr
		}
		if unixPTY, ok := pt.(ptylib.UnixPty); ok {
			_ = unixPTY.Slave().Close()
		}
		backend, pid = &localBackend{Pty: pt, cmd: cmd, stream: stream}, cmd.Process.Pid
	}
	s := attachSession(pid, backend, name, interactiveShellCommand(command))
	mgr.Audit("process.start", "allowed", map[string]any{"pid": s.PID, "shell": name})
	timeout := time.Duration(min(max(intArg(args, "timeout_ms", 8000), 0), 30000)) * time.Millisecond
	// Wait until the command ends, asks for something or the time is up. Its
	// first output says nothing about whether it is done.
	if err = waitPrompt(ctx, s, 0, timeout, startQuiet); err != nil {
		// A call that somebody cancelled takes its command along. When only the
		// connection broke, the command goes on and list_sessions finds it.
		if !connectionLost(ctx) {
			_ = s.terminate()
		}
		return nil, err
	}
	s.readMu.Lock()
	page := s.Output.page(s.Cursor, 0, readLineLimit())
	s.Cursor = page.NextByte
	s.readMu.Unlock()
	return processResult(s, page, true), nil
}
func connectionLost(ctx context.Context) bool {
	done := engine.ExecutionMetaFromContext(ctx).SessionDone
	return done != nil && signalled(done)
}
func normalizePTY(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
}
func looksBlocked(text string) bool {
	if len(text) > 2048 {
		text = text[len(text)-2048:]
	}
	text = ansiRE.ReplaceAllString(normalizePTY(text), "")
	return promptRE.MatchString(text) || questionRE.MatchString(text)
}

// waitSession returns with the first new output, or with prompt=true as
// waitPrompt does.
func waitSession(ctx context.Context, s *processSession, before int64, timeout time.Duration, prompt bool) error {
	if prompt {
		return waitPrompt(ctx, s, before, timeout, interactQuiet)
	}
	return waitOutput(ctx, s, before, timeout, false, 0)
}

// waitPrompt returns when the process ends or its output rests on a prompt.
func waitPrompt(ctx context.Context, s *processSession, before int64, timeout, rest time.Duration) error {
	return waitOutput(ctx, s, before, timeout, true, rest)
}
func waitOutput(ctx context.Context, s *processSession, before int64, timeout time.Duration, prompt bool, rest time.Duration) error {
	if timeout <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		notify := s.Output.notification()
		tail := s.Output.tailAfter(before)
		if s.Output.end() > before {
			if !prompt {
				return nil
			}
			if looksBlocked(tail) {
				quiet := time.NewTimer(rest)
				select {
				case <-ctx.Done():
					quiet.Stop()
					return ctx.Err()
				case <-s.Done:
					quiet.Stop()
					return nil
				case <-notify:
					quiet.Stop()
					continue
				case <-timer.C:
					quiet.Stop()
					return nil
				case <-quiet.C:
					return nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.Done:
			return nil
		case <-notify:
		case <-timer.C:
			return nil
		}
	}
}
func readLineLimit() int {
	if m, err := policy.Global(); err == nil {
		return min(1000, m.Config().FileReadLineLimit)
	}
	return 1000
}
func readProcessOutput(ctx context.Context, args map[string]any) (any, error) {
	s := getSession(intArg(args, "pid", 0))
	if s == nil {
		return nil, fmt.Errorf("process session not found")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := s.readMu.LockContext(ctx); err != nil {
		return nil, err
	}
	defer s.readMu.Unlock()
	offset := intArg(args, "offset", 0)
	length := min(max(intArg(args, "length", readLineLimit()), 1), readLineLimit())
	page := s.Output.page(s.Cursor, offset, length)
	if offset == 0 {
		timeout := time.Duration(min(max(intArg(args, "timeout_ms", 0), 0), 30000)) * time.Millisecond
		if timeout > 0 {
			deadline := time.Now().Add(timeout)
			if page.Text == "" {
				var err error
				if page, err = waitProcessPage(ctx, s, length, timeout); err != nil {
					return nil, err
				}
			}
			if page.Text != "" {
				if err := waitBurst(ctx, s, length, deadline); err != nil {
					return nil, err
				}
				page = s.Output.page(s.Cursor, 0, length)
			}
		}
		s.Cursor = page.NextByte
	}
	return processResult(s, page, false), nil
}

// burstRest is how long the output has to pause before what came so far is
// returned. A build that prints a line now and then is read in a few calls
// instead of one call for each line.
const burstRest = 1200 * time.Millisecond

// waitBurst returns when the process ends, asks something, pauses, has filled
// the page or the time is up.
func waitBurst(ctx context.Context, s *processSession, length int, deadline time.Time) error {
	for {
		notify := s.Output.notification()
		rest := burstRest
		if looksBlocked(s.Output.tailAfter(s.Cursor)) {
			rest = startQuiet
		}
		left := time.Until(deadline)
		if left <= 0 || s.Output.page(s.Cursor, 0, length).RemainingLines > 0 {
			return nil
		}
		timer := time.NewTimer(min(rest, left))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-s.Done:
			timer.Stop()
			return nil
		case <-timer.C:
			return nil
		case <-notify:
			timer.Stop()
		}
	}
}

// Wait for a readable page, since new pipe bytes can end in a partial UTF-8 rune.
func waitProcessPage(ctx context.Context, s *processSession, length int, timeout time.Duration) (outputPage, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		notify := s.Output.notification()
		page := s.Output.page(s.Cursor, 0, length)
		if page.Text != "" {
			return page, nil
		}
		select {
		case <-ctx.Done():
			return outputPage{}, ctx.Err()
		case <-s.Done:
		case <-timer.C:
		case <-notify:
			continue
		}
		return s.Output.page(s.Cursor, 0, length), nil
	}
}
func processResult(s *processSession, page outputPage, initial bool) any {
	s.mu.Lock()
	finished, exitErr := s.Finished, s.Err
	s.mu.Unlock()
	tail, _ := s.Output.tail()
	state := "running"
	if finished {
		state = "finished"
	} else if looksBlocked(tail) {
		state = "waiting for input"
	}
	// Every word here is paid for by the model on each command. A finished
	// command needs its output and exit code; the PID and the position in the
	// output matter only while there is something left to read.
	var b strings.Builder
	complete := finished && page.RemainingLines == 0 && !page.Evicted
	switch {
	case complete:
	case initial:
		fmt.Fprintf(&b, "Process started with PID %d (shell: %s)\nInitial output:\n", s.PID, s.Shell)
	default:
		fmt.Fprintf(&b, "[Reading %d lines from line %d (total: %d lines, %d remaining)]\n", page.ReturnedLines, page.StartLine, page.TotalLines, page.RemainingLines)
	}
	if text := strings.TrimSuffix(normalizePTY(page.Text), "\n"); text != "" {
		b.WriteString(text)
		b.WriteString("\n\n")
	}
	fmt.Fprintf(&b, "Process %d is %s", s.PID, state)
	code, ending := exitStatus(exitErr)
	if finished {
		fmt.Fprintf(&b, " (%s)", ending)
	}
	structured := map[string]any{
		"session_pid": s.PID, "output_contract_version": "013.1", "output_encoding": "utf8_text", "session_retained": true, "process_state": state,
		"initial_output_truncated": page.Evicted || page.RemainingLines > 0 || page.Fragment,
		"continuation":             map[string]any{"tool": "read_process_output", "arguments": map[string]any{"pid": s.PID, "offset": 0}},
		"output_retention":         map[string]any{"unit": "lines", "retained_from_line": page.EvictedLines, "evicted_lines": page.EvictedLines, "total_lines": page.TotalLines, "returned_lines": page.ReturnedLines, "remaining_lines": page.RemainingLines, "supports_absolute_offset": true, "supports_tail_offset": true, "next_byte_offset": page.NextByte, "line_fragment": page.Fragment, "output_evicted": page.Evicted},
	}
	if finished && code >= 0 {
		structured["exit_code"] = code
	}
	if exitErr != nil {
		structured["exit_error"] = policy.Redact(exitErr.Error())
	}
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": b.String()}}, "structuredContent": structured}
}

// exitStatus returns the exit code, or -1 when a signal or an error of the
// system ended the process, and the words for it.
func exitStatus(err error) (int, string) {
	if err == nil {
		return 0, "exit 0"
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() >= 0 {
		return exit.ExitCode(), fmt.Sprintf("exit %d", exit.ExitCode())
	}
	return -1, policy.Redact(err.Error())
}
func interactWithProcess(ctx context.Context, args map[string]any) (any, error) {
	s := getSession(intArg(args, "pid", 0))
	if s == nil {
		return nil, fmt.Errorf("process session not found")
	}
	input, ok := args["input"].(string)
	if !ok || len(input) > maxResponseBytes {
		return nil, fmt.Errorf("invalid or oversized input")
	}
	if err := s.inputMu.LockContext(ctx); err != nil {
		return nil, err
	}
	defer s.inputMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	finished := s.Finished
	s.mu.Unlock()
	if finished {
		return nil, fmt.Errorf("process %d has already finished", s.PID)
	}
	if s.EnforceShellInput {
		if mgr, err := policy.Global(); err != nil {
			return nil, err
		} else if err = mgr.CheckCommandForShell(input, s.Shell); err != nil {
			return nil, err
		}
	}
	if width, height := intArg(args, "columns", 0), intArg(args, "rows", 0); width != 0 || height != 0 {
		if err := ResizeSession(s.PID, width, height); err != nil {
			return nil, err
		}
	}
	before := s.Output.end()
	// Desktop Commander interaction adds the terminal Enter key.
	if !strings.HasSuffix(input, "\n") && !strings.HasSuffix(input, "\r") {
		input += "\n"
	}
	if err := s.writeInput(ctx, input); err != nil {
		return nil, err
	}
	prompt := true
	if v, ok := args["wait_for_prompt"].(bool); ok {
		prompt = v
	}
	timeout := time.Duration(min(max(intArg(args, "timeout_ms", 8000), 0), 30000)) * time.Millisecond
	if err := waitSession(ctx, s, before, timeout, prompt); err != nil {
		return nil, err
	}
	return readProcessOutput(ctx, map[string]any{"pid": s.PID})
}

// ResizeSession is an internal adapter API; the frozen public catalog is unchanged.
func ResizeSession(pid, width, height int) error {
	if width < 1 || height < 1 || width > 1000 || height > 1000 {
		return fmt.Errorf("terminal dimensions must be 1-1000")
	}
	s := getSession(pid)
	if s == nil {
		return fmt.Errorf("session not found")
	}
	s.mu.Lock()
	finished := s.Finished
	s.mu.Unlock()
	if finished {
		return fmt.Errorf("session finished")
	}
	return s.Backend.Resize(width, height)
}
func (s *processSession) terminate() error {
	s.termOnce.Do(func() {
		s.mu.Lock()
		finished := s.Finished
		s.mu.Unlock()
		if finished {
			return
		}
		s.termErr = s.Backend.Terminate()
		_ = s.Backend.Close()
	})
	return s.termErr
}
func forceTerminate(ctx context.Context, args map[string]any) (any, error) {
	s := getSession(intArg(args, "pid", 0))
	if s == nil {
		return nil, fmt.Errorf("process session not found")
	}
	if err := s.terminate(); err != nil {
		return nil, err
	}
	select {
	case <-s.Done:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(5 * time.Second):
		return nil, fmt.Errorf("process termination timed out")
	}
	return textResult(fmt.Sprintf("Force terminated process %d", s.PID)), nil
}
func listSessions(_ context.Context, _ map[string]any) (any, error) {
	procSessions.RLock()
	sessions := make([]*processSession, 0, len(procSessions.m))
	for _, s := range procSessions.m {
		sessions = append(sessions, s)
	}
	procSessions.RUnlock()
	sort.Slice(sessions, func(i, j int) bool { return sessions[i].PID < sessions[j].PID })
	var rows []string
	for _, s := range sessions {
		s.mu.Lock()
		finished := s.Finished
		s.mu.Unlock()
		if finished {
			continue
		}
		tail, _ := s.Output.tail()
		state := "running"
		if looksBlocked(tail) {
			state = "waiting for input"
		}
		rows = append(rows, fmt.Sprintf("PID: %d | State: %s | Blocked: %t | Runtime: %s", s.PID, state, state == "waiting for input", time.Since(s.Started).Round(time.Millisecond)))
	}
	if len(rows) == 0 {
		return textResult("No active terminal sessions."), nil
	}
	return textResult(strings.Join(rows, "\n")), nil
}
func listProcesses(ctx context.Context, _ map[string]any) (any, error) {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "tasklist.exe", "/FO", "CSV")
	} else {
		cmd = exec.CommandContext(ctx, "ps", "-eo", "pid,ppid,rss,%cpu,comm,args")
	}
	cmd.Env = policy.ChildEnv(os.Environ())
	raw, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return processListResult(raw)
}

func processListResult(raw []byte) (any, error) {
	if len(raw) > maxResponseBytes {
		return nil, fmt.Errorf("process list exceeds response budget")
	}
	listing := strings.TrimSpace(string(raw))
	safe := policy.RedactSecrets(listing)
	if len(safe) > maxResponseBytes {
		return nil, fmt.Errorf("process list exceeds response budget after redaction")
	}
	// Some credential patterns span lines. Never report a partial table as a
	// successful complete result when privacy redaction would remove rows.
	if safe == "[REDACTED]" || strings.Count(safe, "\n") != strings.Count(listing, "\n") {
		return nil, fmt.Errorf("process list cannot be returned in full after redaction")
	}
	return textResult(safe), nil
}
func killProcess(_ context.Context, args map[string]any) (any, error) {
	pid := intArg(args, "pid", 0)
	if pid <= 0 {
		return nil, fmt.Errorf("invalid pid")
	}
	if err := terminateSingleProcess(pid); err != nil {
		return nil, err
	}
	return textResult("Terminated process " + strconv.Itoa(pid)), nil
}
func getSession(pid int) *processSession {
	procSessions.RLock()
	defer procSessions.RUnlock()
	return procSessions.m[pid]
}
func filepathBase(path string) string {
	path = strings.ReplaceAll(path, "\\", "/")
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[i+1:]
	}
	return path
}

func (s *processSession) writeInput(ctx context.Context, input string) error {
	done := make(chan error, 1)
	go func() { _, err := io.WriteString(s.Backend, input); done <- err }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		// A partially delivered terminal input cannot be replayed safely.
		// Closing the backend aborts a blocked write and leaves an explicit result.
		_ = s.terminate()
		<-done
		return ctx.Err()
	}
}
