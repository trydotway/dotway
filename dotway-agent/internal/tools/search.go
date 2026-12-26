package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dotway.dev/agent/internal/engine"
	"dotway.dev/agent/internal/policy"
)

type searchSession struct {
	ID         string
	Pattern    string
	Path       string
	Kind       string
	Started    time.Time
	Max        int
	Done       chan struct{}
	Bytes      int
	Capped     bool
	Backend    string
	Early      bool
	EarlyDone  bool
	IgnoreCase bool
	Cancel     context.CancelFunc

	mu      sync.RWMutex
	Status  string
	Results []string
	Err     string
}

func (s *searchSession) add(line string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if (s.Max > 0 && len(s.Results) >= s.Max) || s.Bytes+len(line) > 1024*1024 {
		s.Capped = true
		return false
	}
	s.Results = append(s.Results, line)
	s.Bytes += len(line)
	return true
}

func (s *searchSession) snapshot() (string, []string, string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := append([]string(nil), s.Results...)
	return s.Status, out, s.Err
}

func (s *searchSession) setStatus(status, errText string) {
	s.mu.Lock()
	s.Status = status
	s.Err = errText
	s.mu.Unlock()
}

var searches = struct {
	sync.RWMutex
	m map[string]*searchSession
}{m: map[string]*searchSession{}}

var searchCounter atomic.Uint64

// Most searches end well within this time. Waiting for them saves the caller a
// second call over the network, which costs far more.
const searchFirstAnswer = 1200 * time.Millisecond

func registerSearch(r *engine.Registry) {
	_ = r.Register("start_search", startSearch)
	_ = r.Register("get_more_search_results", getMoreSearchResults)
	_ = r.Register("stop_search", stopSearch)
	_ = r.Register("list_searches", listSearches)
}

func startSearch(ctx context.Context, args map[string]any) (any, error) {
	root, err := strArg(args, "path")
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pattern, err := strArg(args, "pattern")
	if err != nil {
		return nil, err
	}
	kind := optString(args, "searchType", "files")
	if kind != "files" && kind != "content" {
		return nil, fmt.Errorf("invalid searchType")
	}
	ignoreCase := true
	if v, ok := args["ignoreCase"].(bool); ok {
		ignoreCase = v
	}
	literal, _ := args["literalSearch"].(bool)
	includeHidden, _ := args["includeHidden"].(bool)
	filePattern := optString(args, "filePattern", "")
	contextLines := intArg(args, "contextLines", 5)
	if contextLines < 0 {
		contextLines = 0
	}
	if contextLines > 100 {
		contextLines = 100
	}
	maxResults := intArg(args, "maxResults", 1000)
	// Node 1.4.1 treats maxResults=0 as unlimited. Keep a byte budget in
	// searchSession.add so "unlimited" is still bounded in memory.
	if maxResults < 0 {
		maxResults = 0
	}
	if maxResults > 10000 {
		maxResults = 10000
	}
	timeoutMS := intArg(args, "timeout_ms", 30000)
	// timeout_ms=0 means no deadline. Negative values are normalized to no deadline.
	if timeoutMS < 0 {
		timeoutMS = 0
	}
	if timeoutMS > 30000 {
		timeoutMS = 30000
	}

	m, err := policy.Global()
	if err != nil {
		return nil, err
	}
	scope, rel, confined, err := m.OpenPathWithScope(root)
	if err != nil {
		return nil, err
	}
	m.Audit("path.access", "allowed", map[string]any{"path": rel})
	backend := "go-fallback"
	// A pathname-only subprocess cannot inherit the allowlist's root boundary.
	if !confined {
		if _, err := exec.LookPath("rg"); err == nil {
			backend = "ripgrep"
		}
	}

	var searchCtx context.Context
	var cancel context.CancelFunc
	if timeoutMS > 0 {
		searchCtx, cancel = context.WithTimeout(context.Background(), time.Duration(timeoutMS)*time.Millisecond)
	} else {
		searchCtx, cancel = context.WithCancel(context.Background())
	}

	id := fmt.Sprintf("search_%d_%d", searchCounter.Add(1), time.Now().UnixMilli())
	s := &searchSession{
		ID: id, Pattern: pattern, Path: root, Kind: kind, Status: "RUNNING",
		Started: time.Now(), Max: maxResults, Cancel: cancel, Done: make(chan struct{}), Backend: backend,
	}
	s.Early = kind == "files"
	if v, ok := args["earlyTermination"].(bool); ok {
		s.Early = v
	}
	s.IgnoreCase = ignoreCase
	searches.Lock()
	active := 0
	for key, prior := range searches.m {
		prior.mu.RLock()
		status := prior.Status
		prior.mu.RUnlock()
		if status == "RUNNING" {
			active++
		} else if time.Since(prior.Started) > 5*time.Minute || len(searches.m) >= 32 {
			delete(searches.m, key)
		}
	}
	if active >= 8 || len(searches.m) >= 32 {
		searches.Unlock()
		cancel()
		scope.Close()
		return nil, fmt.Errorf("search session capacity reached")
	}
	searches.m[id] = s
	searches.Unlock()
	go func() {
		defer close(s.Done)
		defer s.Cancel()
		defer scope.Close()
		if backend == "ripgrep" {
			runRipgrepSearch(searchCtx, s, pattern, literal, ignoreCase, includeHidden, filePattern, contextLines)
		} else {
			runFallbackSearch(searchCtx, s, scope, rel, pattern, literal, ignoreCase, includeHidden, filePattern, contextLines)
		}
	}()
	select {
	case <-s.Done:
	case <-ctx.Done():
		s.Cancel()
		return nil, ctx.Err()
	case <-time.After(searchFirstAnswer):
	}

	status, results, errText := s.snapshot()
	var b strings.Builder
	fmt.Fprintf(&b, "Started %s search session: %s\nPattern: %q\nPath: %s\nStatus: %s\nRuntime: %s\nTotal results: %d match",
		kindName(kind), id, pattern, root, status, time.Since(s.Started).Round(time.Millisecond), len(results))
	if len(results) != 1 {
		b.WriteString("es")
	}
	if errText != "" {
		b.WriteString("\nError: ")
		b.WriteString(errText)
	}
	if len(results) > 0 {
		b.WriteString("\n\nInitial results:\n")
		for _, item := range results[:minInt(len(results), 20)] {
			if kind == "files" {
				b.WriteString("📁 ")
			}
			b.WriteString(item)
			b.WriteByte('\n')
		}
	}
	if status == "COMPLETED" {
		b.WriteString("\n✅ Search completed.")
	} else {
		b.WriteString("\n⏳ Search is running. Use get_more_search_results for pagination.")
	}
	return textResult(strings.TrimSpace(b.String())), nil
}

func runRipgrepSearch(ctx context.Context, s *searchSession, pattern string, literal, ignoreCase, includeHidden bool, filePattern string, contextLines int) {
	defer s.Cancel()
	if s.Kind == "files" {
		runRipgrepFiles(ctx, s, pattern, literal, ignoreCase, includeHidden, filePattern)
		return
	}
	args := []string{"--json", "--line-number", "--with-filename", "--no-heading", "--color", "never"}
	if ignoreCase {
		args = append(args, "--ignore-case")
	}
	if literal {
		args = append(args, "--fixed-strings")
	}
	if includeHidden {
		args = append(args, "--hidden")
	}
	args = append(args, "--glob", "!.git/**", "--glob", "!node_modules/**")
	if filePattern != "" {
		for _, g := range splitFilePatterns(filePattern) {
			args = append(args, "--glob", g)
		}
	}
	if contextLines > 0 {
		args = append(args, "--context", strconv.Itoa(contextLines))
	}
	if !includeHidden {
		args = append(args, "--glob", "!.*", "--glob", "!**/.*")
	}
	args = append(args, "--", pattern, s.Path)
	runRG(ctx, s, args, nil)
}

func runRipgrepFiles(ctx context.Context, s *searchSession, pattern string, literal, ignoreCase, includeHidden bool, filePattern string) {
	args := []string{"--files"}
	if includeHidden {
		args = append(args, "--hidden")
	}
	args = append(args, "--glob", "!.git/**", "--glob", "!node_modules/**")
	if filePattern != "" {
		for _, g := range splitFilePatterns(filePattern) {
			args = append(args, "--glob", g)
		}
	}
	if !includeHidden {
		args = append(args, "--glob", "!.*", "--glob", "!**/.*")
	}
	args = append(args, "--", s.Path)
	matcher, err := filenameMatcher(pattern, literal, ignoreCase)
	if err != nil {
		s.setStatus("FAILED", err.Error())
		return
	}
	runRG(ctx, s, args, func(line string) bool {
		return matcher(filepath.Base(line))
	})
}

func runRG(ctx context.Context, s *searchSession, args []string, accept func(string) bool) {
	cmd := exec.CommandContext(ctx, "rg", args...)
	cmd.Env = policy.ChildEnv(os.Environ())
	cmd.WaitDelay = 2 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		s.setStatus("FAILED", err.Error())
		return
	}
	var stderr limitedSearchError
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		s.setStatus("FAILED", err.Error())
		return
	}

	sc := bufio.NewScanner(stdout)
	buf := make([]byte, 64*1024)
	sc.Buffer(buf, 4*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if s.Kind == "content" {
			var event struct {
				Type string
				Data struct {
					Path       struct{ Text string }
					Lines      struct{ Text string }
					LineNumber int `json:"line_number"`
				}
			}
			if err := json.Unmarshal(sc.Bytes(), &event); err != nil {
				s.Cancel()
				s.setStatus("FAILED", "invalid ripgrep event")
				break
			}
			if event.Type != "match" && event.Type != "context" {
				continue
			}
			line = fmt.Sprintf("%s:%d:%s", event.Data.Path.Text, event.Data.LineNumber, strings.TrimSuffix(strings.TrimSuffix(event.Data.Lines.Text, "\n"), "\r"))
		}
		if len(line) > 8192 {
			line = line[:8192] + " [line preview bounded]"
		}
		if accept != nil && !accept(line) {
			continue
		}
		if !s.add(line) {
			s.Cancel()
			break
		}
		if s.exactFileHit(line) {
			s.Cancel()
			break
		}
	}
	if sc.Err() != nil {
		s.Cancel()
	}
	waitErr := cmd.Wait()
	errText := stderr.String()
	if sc.Err() != nil {
		s.setStatus("FAILED", sc.Err().Error())
		return
	}
	if ctx.Err() != nil {
		status, results, _ := s.snapshot()
		_ = status
		s.mu.RLock()
		capped := s.Capped || s.EarlyDone
		s.mu.RUnlock()
		if (s.Max > 0 && len(results) >= s.Max) || capped {
			s.setStatus("COMPLETED", "")
		} else {
			message := ""
			if ctx.Err() == context.DeadlineExceeded {
				message = "search deadline exceeded"
			}
			s.setStatus("STOPPED", message)
		}
		return
	}
	if sc.Err() != nil {
		s.setStatus("FAILED", sc.Err().Error())
		return
	}
	if waitErr != nil {
		if ee, ok := waitErr.(*exec.ExitError); ok && ee.ExitCode() == 1 {
			s.setStatus("COMPLETED", "")
			return
		}
		if errText == "" {
			errText = waitErr.Error()
		}
		s.setStatus("FAILED", strings.TrimSpace(errText))
		return
	}
	s.setStatus("COMPLETED", "")
}

func splitFilePatterns(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool { return r == '|' || r == ',' || r == ';' })
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return []string{raw}
	}
	return out
}

func filenameMatcher(pattern string, literal, ignoreCase bool) (func(string) bool, error) {
	if literal {
		if ignoreCase {
			want := strings.ToLower(pattern)
			return func(s string) bool { return strings.Contains(strings.ToLower(s), want) }, nil
		}
		return func(s string) bool { return strings.Contains(s, pattern) }, nil
	}
	if strings.ContainsAny(pattern, "*?[") && !strings.ContainsAny(pattern, "^$()|\\\\") && !strings.Contains(pattern, ".*") {
		if _, err := filepath.Match(pattern, ""); err != nil {
			return nil, err
		}
		pat := pattern
		if ignoreCase {
			pat = strings.ToLower(pat)
			return func(s string) bool {
				ok, _ := filepath.Match(pat, strings.ToLower(s))
				return ok
			}, nil
		}
		return func(s string) bool {
			ok, _ := filepath.Match(pat, s)
			return ok
		}, nil
	}
	if ignoreCase {
		pattern = "(?i)" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	return re.MatchString, nil
}

func getMoreSearchResults(_ context.Context, args map[string]any) (any, error) {
	id := optString(args, "sessionId", "")
	if id == "" {
		id = optString(args, "session_id", "")
	}
	searches.RLock()
	s := searches.m[id]
	searches.RUnlock()
	if s == nil {
		return nil, fmt.Errorf("search session not found")
	}
	status, results, errText := s.snapshot()
	offset := intArg(args, "offset", 0)
	length := intArg(args, "length", 100)
	if length <= 0 {
		length = 100
	}
	if length > 10000 {
		length = 10000
	}
	start := offset
	if offset < 0 {
		start = len(results) + offset
		if start < 0 {
			start = 0
		}
		length = min(len(results)-start, 10000)
	}
	if start > len(results) {
		start = len(results)
	}
	end := minInt(len(results), start+length)
	for size, i := 0, start; i < end; i++ {
		size += len(results[i]) + 1
		if size > maxResponseBytes {
			end = i
			break
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Search session: %s\nStatus: %s\nResults %d-%d of %d", s.ID, status, start, end, len(results))
	if errText != "" {
		b.WriteString("\nError: ")
		b.WriteString(errText)
	}
	if end > start {
		b.WriteString("\n\n")
		b.WriteString(strings.Join(results[start:end], "\n"))
	}
	result := textResult(b.String())
	s.mu.RLock()
	capped := s.Capped
	s.mu.RUnlock()
	result["structuredContent"] = map[string]any{"session_id": s.ID, "backend": s.Backend, "capped": capped, "next_offset": end, "total_results": len(results), "status": status}
	return result, nil
}

func stopSearch(_ context.Context, args map[string]any) (any, error) {
	id := optString(args, "sessionId", "")
	if id == "" {
		id = optString(args, "session_id", "")
	}
	searches.RLock()
	s := searches.m[id]
	searches.RUnlock()
	if s == nil {
		return nil, fmt.Errorf("search session not found")
	}
	s.Cancel()
	select {
	case <-s.Done:
	default:
		s.setStatus("STOPPED", "")
	}
	return textResult("Stopped search session: " + id), nil
}

func listSearches(_ context.Context, _ map[string]any) (any, error) {
	searches.RLock()
	ids := make([]string, 0, len(searches.m))
	for id := range searches.m {
		ids = append(ids, id)
	}
	searches.RUnlock()
	sort.Strings(ids)
	var rows []string
	for _, id := range ids {
		searches.RLock()
		s := searches.m[id]
		searches.RUnlock()
		if s == nil {
			continue
		}
		status, results, _ := s.snapshot()
		rows = append(rows, fmt.Sprintf("%s %s %s %q (%d results, runtime %s)",
			s.ID, status, s.Kind, s.Pattern, len(results), time.Since(s.Started).Round(time.Millisecond)))
	}
	if len(rows) == 0 {
		return textResult("No active search sessions."), nil
	}
	return textResult(strings.Join(rows, "\n")), nil
}

func kindName(kind string) string {
	if kind == "content" {
		return "content"
	}
	return "file"
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func (s *searchSession) exactFileHit(path string) bool {
	if s.Kind != "files" || !s.Early {
		return false
	}
	name, want := filepath.Base(path), s.Pattern
	if s.IgnoreCase {
		name, want = strings.ToLower(name), strings.ToLower(want)
	}
	if name != want {
		return false
	}
	s.mu.Lock()
	s.EarlyDone = true
	s.mu.Unlock()
	return true
}
