package xray

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	cdruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

const (
	maxOutput   = 64 * 1024
	maxSnapshot = 96 * 1024
	maxFind     = 50
)

type Lease struct {
	ID        string
	Actor     string
	ExpiresAt time.Time
}

type ConsoleEntry struct {
	At    time.Time `json:"at"`
	Level string    `json:"level"`
	Text  string    `json:"text"`
}

type NetworkEntry struct {
	At       time.Time `json:"at"`
	Method   string    `json:"method"`
	URL      string    `json:"url"`
	Resource string    `json:"resource"`
}

type Runtime struct {
	cfg    Config
	mu     sync.Mutex
	initMu sync.Mutex

	allocCtx    context.Context
	allocCancel context.CancelFunc
	rootCtx     context.Context
	ctx         context.Context
	cancel      context.CancelFunc
	ready       bool

	lastSnapshot  string
	snapshotLines []string
	snapshotLower []string
	refs          map[string]string
	lease         *Lease
	console       []ConsoleEntry
	network       []NetworkEntry
	tabContexts   map[target.ID]context.Context
	tabCancels    map[target.ID]context.CancelFunc
	activeTarget  target.ID
	rootTarget    target.ID
}

func New(cfg Config) *Runtime {
	if cfg.LockTTL <= 0 {
		cfg.LockTTL = 60 * time.Second
	}
	return &Runtime{
		cfg:         cfg,
		refs:        map[string]string{},
		tabContexts: map[target.ID]context.Context{},
		tabCancels:  map[target.ID]context.CancelFunc{},
	}
}

func (r *Runtime) Close() {
	r.initMu.Lock()
	defer r.initMu.Unlock()

	r.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(r.tabCancels))
	for _, cancel := range r.tabCancels {
		cancels = append(cancels, cancel)
	}
	if len(cancels) == 0 && r.cancel != nil {
		cancels = append(cancels, r.cancel)
	}
	allocCancel := r.allocCancel
	r.cancel = nil
	r.allocCancel = nil
	r.ctx = nil
	r.rootCtx = nil
	r.allocCtx = nil
	r.ready = false
	r.lastSnapshot = ""
	r.snapshotLines = nil
	r.snapshotLower = nil
	r.refs = map[string]string{}
	r.lease = nil
	r.tabContexts = map[target.ID]context.Context{}
	r.tabCancels = map[target.ID]context.CancelFunc{}
	r.activeTarget = ""
	r.rootTarget = ""
	r.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}
	if allocCancel != nil {
		allocCancel()
	}
}

func (r *Runtime) ensure(ctx context.Context) (context.Context, error) {
	r.initMu.Lock()
	defer r.initMu.Unlock()

	r.mu.Lock()
	if r.ready && r.ctx != nil {
		out := r.ctx
		r.mu.Unlock()
		return out, nil
	}
	r.mu.Unlock()

	var allocCtx context.Context
	var allocCancel context.CancelFunc
	if r.cfg.CDPEndpoint != "" {
		allocCtx, allocCancel = chromedp.NewRemoteAllocator(context.Background(), r.cfg.CDPEndpoint)
	} else {
		opts := append(chromedp.DefaultExecAllocatorOptions[:],
			chromedp.Flag("headless", r.cfg.Headless),
			chromedp.Flag("disable-gpu", true),
			chromedp.Flag("no-first-run", true),
			chromedp.Flag("no-default-browser-check", true),
			chromedp.Flag("disable-background-networking", true),
		)
		if r.cfg.ExecutablePath != "" {
			opts = append(opts, chromedp.ExecPath(r.cfg.ExecutablePath))
		}
		allocCtx, allocCancel = chromedp.NewExecAllocator(context.Background(), opts...)
	}
	tabCtx, tabCancel := chromedp.NewContext(allocCtx)
	stop := context.AfterFunc(ctx, tabCancel)
	err := chromedp.Run(tabCtx, network.Enable(), cdruntime.Enable())
	stop()
	if err != nil {
		tabCancel()
		allocCancel()
		return nil, fmt.Errorf("X-Ray CDP unavailable: %w", err)
	}
	r.installListeners(tabCtx)
	var targetID target.ID
	if state := chromedp.FromContext(tabCtx); state != nil && state.Target != nil {
		targetID = state.Target.TargetID
	}

	r.mu.Lock()
	if r.ready {
		r.mu.Unlock()
		tabCancel()
		allocCancel()
		return r.ctx, nil
	}
	r.allocCtx, r.allocCancel = allocCtx, allocCancel
	r.rootCtx = tabCtx
	r.ctx, r.cancel = tabCtx, tabCancel
	r.ready = true
	if targetID != "" {
		r.tabContexts[targetID] = tabCtx
		r.tabCancels[targetID] = tabCancel
		r.activeTarget = targetID
		r.rootTarget = targetID
	}
	r.mu.Unlock()
	return tabCtx, nil
}

func (r *Runtime) operationContext(parent context.Context) (context.Context, func(), error) {
	if err := parent.Err(); err != nil {
		return nil, nil, err
	}
	base, err := r.ensure(parent)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithCancel(base)
	stop := context.AfterFunc(parent, cancel)
	cleanup := func() {
		stop()
		cancel()
	}
	return ctx, cleanup, nil
}

func (r *Runtime) run(parent context.Context, actions ...chromedp.Action) error {
	ctx, cleanup, err := r.operationContext(parent)
	if err != nil {
		return err
	}
	err = chromedp.Run(ctx, actions...)
	cleanup()
	if err != nil && parent.Err() == nil && isCDPDisconnect(err) {
		r.Close()
	}
	return err
}

func isCDPDisconnect(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	for _, marker := range []string{
		"target closed",
		"browser closed",
		"connection closed",
		"websocket",
		"could not dial",
		"unexpected eof",
	} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}

func (r *Runtime) installListeners(ctx context.Context) {
	chromedp.ListenTarget(ctx, func(ev any) {
		switch e := ev.(type) {
		case *cdruntime.EventConsoleAPICalled:
			parts := make([]string, 0, len(e.Args))
			for _, arg := range e.Args {
				if len(arg.Value) > 0 {
					parts = append(parts, string(arg.Value))
				} else if arg.Description != "" {
					parts = append(parts, arg.Description)
				}
			}
			r.addConsole(string(e.Type), strings.Join(parts, " "))
		case *cdruntime.EventExceptionThrown:
			if e.ExceptionDetails != nil {
				r.addConsole("error", e.ExceptionDetails.Text)
			}
		case *network.EventRequestWillBeSent:
			if e.Request != nil {
				r.addNetwork(e.Request.Method, sanitizeURL(e.Request.URL), string(e.Type))
			}
		}
	})
}

func (r *Runtime) addConsole(level, text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.console = append(r.console, ConsoleEntry{At: time.Now().UTC(), Level: normalizeLevel(level), Text: sanitize(text, 4000)})
	if len(r.console) > 500 {
		r.console = append([]ConsoleEntry(nil), r.console[len(r.console)-500:]...)
	}
}

func (r *Runtime) addNetwork(method, rawURL, resource string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.network = append(r.network, NetworkEntry{At: time.Now().UTC(), Method: method, URL: rawURL, Resource: resource})
	if len(r.network) > 1000 {
		r.network = append([]NetworkEntry(nil), r.network[len(r.network)-1000:]...)
	}
}

func (r *Runtime) activeLeaseLocked() *Lease {
	if r.lease != nil && time.Now().After(r.lease.ExpiresAt) {
		r.lease = nil
	}
	return r.lease
}

func (r *Runtime) Session(action, sessionID, actor string) (map[string]any, error) {
	if actor == "" {
		actor = "local"
	}
	if len(actor) > 256 {
		actor = actor[:256]
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	active := r.activeLeaseLocked()
	switch action {
	case "status":
		locked := active != nil
		var expires int64
		if active != nil {
			expires = maxInt64(0, active.ExpiresAt.Sub(time.Now()).Milliseconds())
		}
		state := map[string]any{"locked": locked, "expires_in_ms": expires}
		text := "{\"locked\":" + strconv.FormatBool(locked) + ",\"expires_in_ms\":" + strconv.FormatInt(expires, 10) + "}"
		return trustedTextResult(text, state), nil
	case "acquire":
		if active != nil {
			return nil, errors.New("X-Ray browser is busy; another session holds the write lease")
		}
		id := uuidLike()
		r.lease = &Lease{ID: id, Actor: actor, ExpiresAt: time.Now().Add(r.cfg.LockTTL)}
		expires := r.cfg.LockTTL.Milliseconds()
		state := map[string]any{"locked": true, "session_id": id, "expires_in_ms": expires}
		text := "{\"locked\":true,\"session_id\":" + strconv.Quote(id) + ",\"expires_in_ms\":" + strconv.FormatInt(expires, 10) + "}"
		return trustedTextResult(text, state), nil
	case "renew", "release":
		lease, err := r.requireLeaseLocked(sessionID, actor)
		if err != nil {
			return nil, err
		}
		if action == "release" {
			r.lease = nil
			state := map[string]any{"locked": false, "released": true}
			return trustedTextResult("{\"locked\":false,\"released\":true}", state), nil
		}
		lease.ExpiresAt = time.Now().Add(r.cfg.LockTTL)
		expires := r.cfg.LockTTL.Milliseconds()
		state := map[string]any{"locked": true, "session_id": lease.ID, "expires_in_ms": expires}
		text := "{\"locked\":true,\"session_id\":" + strconv.Quote(lease.ID) + ",\"expires_in_ms\":" + strconv.FormatInt(expires, 10) + "}"
		return trustedTextResult(text, state), nil
	default:
		return nil, errors.New("browser.session action must be acquire, renew, release or status")
	}
}

func (r *Runtime) requireLease(sessionID, actor string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	lease, err := r.requireLeaseLocked(sessionID, actor)
	if err == nil {
		lease.ExpiresAt = time.Now().Add(r.cfg.LockTTL)
	}
	return err
}

func (r *Runtime) requireLeaseLocked(sessionID, actor string) (*Lease, error) {
	active := r.activeLeaseLocked()
	if active == nil {
		return nil, errors.New("X-Ray write lease required; call browser.session action=acquire first")
	}
	if sessionID == "" || sessionID != active.ID {
		return nil, errors.New("X-Ray browser is locked by another session")
	}
	if actor == "" {
		actor = "local"
	}
	if active.Actor != actor {
		return nil, errors.New("X-Ray browser lease belongs to another caller")
	}
	return active, nil
}

type snapshotPayload struct {
	URL   string            `json:"url"`
	Lines []string          `json:"lines"`
	Refs  map[string]string `json:"refs"`
}

func (r *Runtime) Snapshot(ctx context.Context, targetSelector string, depth int, boxes bool) (map[string]any, error) {
	if depth <= 0 || depth > 20 {
		depth = 20
	}
	script := snapshotScript(targetSelector, depth, boxes)
	var payload snapshotPayload
	if err := r.run(ctx, chromedp.Evaluate(script, &payload)); err != nil {
		return nil, fmt.Errorf("X-Ray snapshot failed: %w", err)
	}
	body := strings.Join(payload.Lines, "\n")
	text := sanitize(fmt.Sprintf("### Page\n- Page URL: %s\n### Snapshot\n```yaml\n%s\n```", payload.URL, body), maxSnapshot)
	lines := strings.Split(text, "\n")
	lower := make([]string, len(lines))
	for i, line := range lines {
		lower[i] = strings.ToLower(line)
	}
	r.mu.Lock()
	r.lastSnapshot = text
	r.snapshotLines = lines
	r.snapshotLower = lower
	r.refs = payload.Refs
	r.mu.Unlock()
	meta := map[string]any{"engine": "go-cdp", "captured_at": time.Now().UTC().Format(time.RFC3339Nano), "characters": len(text)}
	return textResult(text, meta), nil
}

func (r *Runtime) ensureSnapshot(ctx context.Context, refresh bool) (string, error) {
	r.mu.Lock()
	current := r.lastSnapshot
	r.mu.Unlock()
	if refresh || current == "" {
		if _, err := r.Snapshot(ctx, "", 20, false); err != nil {
			return "", err
		}
		r.mu.Lock()
		current = r.lastSnapshot
		r.mu.Unlock()
	}
	return current, nil
}

func (r *Runtime) Find(ctx context.Context, query string, limit int, refresh bool) (map[string]any, error) {
	if _, err := r.ensureSnapshot(ctx, refresh); err != nil {
		return nil, err
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil, errors.New("query is required")
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > maxFind {
		limit = maxFind
	}
	r.mu.Lock()
	lines := r.snapshotLines
	lower := r.snapshotLower
	matches := make([]map[string]any, 0, minInt(limit, 8))
	type packed struct {
		line      int
		ref, text string
	}
	packedMatches := make([]packed, 0, minInt(limit, 8))
	for i, low := range lower {
		if strings.Contains(low, q) {
			ref := refFromLine(lines[i])
			text := strings.TrimSpace(lines[i])
			matches = append(matches, map[string]any{"line": i + 1, "ref": ref, "text": text})
			packedMatches = append(packedMatches, packed{line: i + 1, ref: ref, text: text})
			if len(matches) >= limit {
				break
			}
		}
	}
	r.mu.Unlock()
	var b strings.Builder
	b.Grow(96 + len(packedMatches)*100)
	b.WriteString("{\n  \"query\": ")
	b.WriteString(strconv.Quote(query))
	b.WriteString(",\n  \"matches\": [")
	for i, m := range packedMatches {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString("\n    {\n      \"line\": ")
		b.WriteString(strconv.Itoa(m.line))
		b.WriteString(",\n      \"ref\": ")
		if m.ref == "" {
			b.WriteString("null")
		} else {
			b.WriteString(strconv.Quote(m.ref))
		}
		b.WriteString(",\n      \"text\": ")
		b.WriteString(strconv.Quote(m.text))
		b.WriteString("\n    }")
	}
	if len(packedMatches) > 0 {
		b.WriteByte('\n')
	}
	b.WriteString("  ]\n}")
	state := map[string]any{"query": query, "matches": matches}
	return textResult(b.String(), state), nil
}

func (r *Runtime) Inspect(ctx context.Context, ref string, refresh bool) (map[string]any, error) {
	snapshot, err := r.ensureSnapshot(ctx, refresh)
	if err != nil {
		return nil, err
	}
	ref = strings.TrimSpace(strings.TrimPrefix(ref, "ref="))
	if ref == "" {
		return nil, errors.New("ref is required")
	}
	lines := strings.Split(snapshot, "\n")
	idx := -1
	for i, line := range lines {
		if strings.Contains(line, "[ref="+ref+"]") {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, errors.New("ref not found in current snapshot; call browser.snapshot again")
	}
	from, to := idx-2, idx+3
	if from < 0 {
		from = 0
	}
	if to > len(lines) {
		to = len(lines)
	}
	return textResult(strings.Join(lines[from:to], "\n"), map[string]any{"ref": ref, "line": idx + 1}), nil
}

func (r *Runtime) Navigate(ctx context.Context, rawURL, sessionID, actor string) (map[string]any, error) {
	if err := r.requireLease(sessionID, actor); err != nil {
		return nil, err
	}
	u, err := ValidateURL(rawURL)
	if err != nil {
		return nil, err
	}
	if err := r.run(ctx, chromedp.Navigate(u)); err != nil {
		return nil, err
	}
	r.invalidateSnapshot(true)
	return textResult("### Page\n- Page URL: "+u, map[string]any{"engine": "go-cdp"}), nil
}

func (r *Runtime) Click(ctx context.Context, ref, element, button string, double bool, sessionID, actor string) (map[string]any, error) {
	if err := r.requireLease(sessionID, actor); err != nil {
		return nil, err
	}
	selector, err := r.selectorFor(ctx, ref, element)
	if err != nil {
		return nil, err
	}
	if button == "" {
		button = "left"
	}
	script := clickScript(selector, button, double)
	var ok bool
	if err := r.run(ctx, chromedp.Evaluate(script, &ok)); err != nil || !ok {
		if element == "" {
			if err != nil {
				return nil, err
			}
			return nil, errors.New("ref not found in current snapshot; call browser.snapshot again")
		}
		if _, e := r.Snapshot(ctx, "", 20, false); e != nil {
			return nil, e
		}
		selector, e := r.selectorFor(ctx, ref, element)
		if e != nil {
			return nil, e
		}
		script = clickScript(selector, button, double)
		if e := r.run(ctx, chromedp.Evaluate(script, &ok)); e != nil || !ok {
			if e != nil {
				return nil, e
			}
			return nil, errors.New("browser click failed")
		}
	}
	r.invalidateSnapshot(false)
	return textResult("Click completed", map[string]any{"engine": "go-cdp"}), nil
}

func (r *Runtime) Fill(ctx context.Context, ref, element, text string, submit, slowly bool, sessionID, actor string) (map[string]any, error) {
	if err := r.requireLease(sessionID, actor); err != nil {
		return nil, err
	}
	selector, err := r.selectorFor(ctx, ref, element)
	if err != nil {
		return nil, err
	}
	if slowly {
		if err := r.run(ctx,
			chromedp.Focus(selector, chromedp.ByQuery),
			chromedp.SetValue(selector, "", chromedp.ByQuery),
			chromedp.SendKeys(selector, text, chromedp.ByQuery),
		); err != nil {
			return nil, err
		}
		if submit {
			var ok bool
			_ = r.run(ctx, chromedp.Evaluate(submitScript(selector), &ok))
		}
	} else {
		var ok bool
		if err := r.run(ctx, chromedp.Evaluate(fillScript(selector, text, submit), &ok)); err != nil || !ok {
			if err != nil {
				return nil, err
			}
			return nil, errors.New("browser fill failed")
		}
	}
	r.invalidateSnapshot(false)
	return textResult("Text entered", map[string]any{"engine": "go-cdp"}), nil
}

func (r *Runtime) Console(level string, all bool) map[string]any {
	r.mu.Lock()
	entries := append([]ConsoleEntry(nil), r.console...)
	r.mu.Unlock()
	want := levelRank(level)
	var lines []string
	for _, e := range entries {
		if all || levelRank(e.Level) <= want {
			lines = append(lines, fmt.Sprintf("%s [%s] %s", e.At.Format(time.RFC3339Nano), e.Level, e.Text))
		}
	}
	return textResult(sanitize(strings.Join(lines, "\n"), maxOutput), map[string]any{"engine": "go-cdp"})
}

func (r *Runtime) Network(includeStatic bool, filter string) map[string]any {
	r.mu.Lock()
	entries := append([]NetworkEntry(nil), r.network...)
	r.mu.Unlock()
	q := strings.ToLower(filter)
	var lines []string
	for _, e := range entries {
		if !includeStatic && isStaticResource(e.Resource, e.URL) {
			continue
		}
		line := fmt.Sprintf("%s %s %s %s", e.At.Format(time.RFC3339Nano), e.Method, e.Resource, e.URL)
		if q != "" && !strings.Contains(strings.ToLower(line), q) {
			continue
		}
		lines = append(lines, line)
	}
	return textResult(sanitize(strings.Join(lines, "\n"), maxOutput), map[string]any{"engine": "go-cdp"})
}

func (r *Runtime) Tabs(ctx context.Context, action string, index int, rawURL, sessionID, actor string) (map[string]any, error) {
	if err := r.requireLease(sessionID, actor); err != nil {
		return nil, err
	}
	cctx, cleanup, err := r.operationContext(ctx)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	browser := chromedp.FromContext(cctx).Browser
	if browser == nil {
		return nil, errors.New("X-Ray browser unavailable")
	}
	bctx := cdp.WithExecutor(cctx, browser)
	infos, err := target.GetTargets().Do(bctx)
	if err != nil {
		if ctx.Err() == nil && isCDPDisconnect(err) {
			r.Close()
		}
		return nil, err
	}
	pages := make([]*target.Info, 0)
	for _, info := range infos {
		if info.Type == "page" {
			pages = append(pages, info)
		}
	}
	sort.Slice(pages, func(i, j int) bool { return string(pages[i].TargetID) < string(pages[j].TargetID) })
	switch action {
	case "list":
		state := tabsState(pages)
		return textJSONPretty(state), nil
	case "new":
		u := "about:blank"
		if rawURL != "" {
			u, err = ValidateURL(rawURL)
			if err != nil {
				return nil, err
			}
		}
		id, err := target.CreateTarget(u).Do(bctx)
		if err != nil {
			return nil, err
		}
		r.invalidateSnapshot(true)
		return textJSON(map[string]any{"created": true, "target_id": id}), nil
	case "select":
		if index < 0 || index >= len(pages) {
			return nil, errors.New("invalid tab index")
		}
		selected := pages[index].TargetID
		if err := target.ActivateTarget(selected).Do(bctx); err != nil {
			return nil, err
		}
		if err := r.selectTarget(ctx, selected); err != nil {
			return nil, err
		}
		r.invalidateSnapshot(true)
		return textJSON(map[string]any{"selected": index, "target_id": selected}), nil
	case "close":
		if index < 0 || index >= len(pages) {
			return nil, errors.New("invalid tab index")
		}
		closed := pages[index].TargetID
		if err := target.CloseTarget(closed).Do(bctx); err != nil {
			return nil, err
		}
		r.dropTarget(closed)
		r.invalidateSnapshot(true)
		return textJSON(map[string]any{"closed": index}), nil
	default:
		return nil, errors.New("browser.tabs action must be list, new, select or close")
	}
}

func (r *Runtime) selectTarget(parent context.Context, id target.ID) error {
	r.initMu.Lock()
	defer r.initMu.Unlock()

	r.mu.Lock()
	if cached := r.tabContexts[id]; cached != nil {
		r.ctx = cached
		r.cancel = r.tabCancels[id]
		r.activeTarget = id
		r.mu.Unlock()
		return nil
	}
	root := r.rootCtx
	r.mu.Unlock()
	if root == nil {
		return errors.New("X-Ray browser unavailable")
	}

	next, nextCancel := chromedp.NewContext(root, chromedp.WithTargetID(id))
	stop := context.AfterFunc(parent, nextCancel)
	err := chromedp.Run(next, network.Enable(), cdruntime.Enable())
	stop()
	if err != nil {
		nextCancel()
		return err
	}
	r.installListeners(next)

	r.mu.Lock()
	r.tabContexts[id] = next
	r.tabCancels[id] = nextCancel
	r.ctx = next
	r.cancel = nextCancel
	r.activeTarget = id
	r.mu.Unlock()
	return nil
}

func (r *Runtime) dropTarget(id target.ID) {
	r.mu.Lock()
	cancel := r.tabCancels[id]
	if id == r.rootTarget {
		cancel = nil
	}
	delete(r.tabContexts, id)
	delete(r.tabCancels, id)
	if r.activeTarget == id {
		r.ctx = r.rootCtx
		r.cancel = nil
		r.activeTarget = ""
		for nextID, next := range r.tabContexts {
			r.ctx = next
			r.cancel = r.tabCancels[nextID]
			r.activeTarget = nextID
			break
		}
	}
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (r *Runtime) selectorFor(ctx context.Context, ref, element string) (string, error) {
	ref = strings.TrimSpace(strings.TrimPrefix(ref, "ref="))
	r.mu.Lock()
	selector := r.refs[ref]
	r.mu.Unlock()
	if selector != "" {
		return selector, nil
	}
	if element != "" {
		if _, err := r.Snapshot(ctx, "", 20, false); err != nil {
			return "", err
		}
		q := strings.ToLower(element)
		r.mu.Lock()
		snapshot := r.lastSnapshot
		refs := make(map[string]string, len(r.refs))
		for k, v := range r.refs {
			refs[k] = v
		}
		r.mu.Unlock()
		var candidates []string
		for _, line := range strings.Split(snapshot, "\n") {
			if strings.Contains(strings.ToLower(line), q) {
				if rr := refFromLine(line); rr != "" {
					candidates = append(candidates, rr)
				}
			}
		}
		if len(candidates) == 1 {
			return refs[candidates[0]], nil
		}
	}
	return "", errors.New("ref not found in current snapshot; call browser.snapshot again")
}

func (r *Runtime) invalidateSnapshot(clearRefs bool) {
	r.mu.Lock()
	r.lastSnapshot = ""
	r.snapshotLines = nil
	r.snapshotLower = nil
	if clearRefs {
		r.refs = map[string]string{}
	}
	r.mu.Unlock()
}

func snapshotScript(targetSelector string, depth int, boxes bool) string {
	targetJSON, _ := json.Marshal(targetSelector)
	return fmt.Sprintf(`(() => {
 const target=%s, maxDepth=%d, includeBoxes=%t;
 const root=target?document.querySelector(target):(document.body||document.documentElement);
 if(!root)return {lines:[],refs:{}};
 const lines=[], refs={}; let seq=0;
 const esc=(s)=>String(s||'').replace(/[\\\n\r"]/g,m=>({"\\":"\\\\","\n":" ","\r":" ","\"":"\\\""}[m]));
 const css=(el)=>{
   if(el.id)return '#'+CSS.escape(el.id);
   const parts=[]; let cur=el;
   while(cur&&cur.nodeType===1&&cur!==document.documentElement){
     let p=cur.tagName.toLowerCase();
     if(cur.parentElement){
       const same=[...cur.parentElement.children].filter(x=>x.tagName===cur.tagName);
       if(same.length>1)p+=':nth-of-type('+(same.indexOf(cur)+1)+')';
     }
     parts.unshift(p); cur=cur.parentElement;
   }
   return parts.join(' > ');
 };
 const role=(el)=>{
   const r=el.getAttribute('role'); if(r)return r;
   const t=el.tagName.toLowerCase();
   if(t==='a')return 'link'; if(t==='button')return 'button'; if(t==='textarea')return 'textbox';
   if(t==='select')return 'combobox'; if(t==='img')return 'img';
   if(/^h[1-6]$/.test(t))return 'heading';
   if(t==='input'){
     const ty=(el.getAttribute('type')||'text').toLowerCase();
     if(['button','submit','reset'].includes(ty))return 'button';
     if(ty==='checkbox')return 'checkbox'; if(ty==='radio')return 'radio';
     return 'textbox';
   }
   if(t==='form')return 'form'; if(t==='nav')return 'navigation'; if(t==='main')return 'main';
   return '';
 };
 const name=(el)=>{
   const aria=el.getAttribute('aria-label')||el.getAttribute('alt')||el.getAttribute('title');
   if(aria)return aria.trim().slice(0,240);
   if(el.tagName==='INPUT'&&el.value)return String(el.value).slice(0,240);
   const rr=role(el);
   if(rr)return String(el.innerText||el.textContent||'').replace(/\s+/g,' ').trim().slice(0,240);
   const direct=[...el.childNodes].filter(n=>n.nodeType===Node.TEXT_NODE).map(n=>n.textContent||'').join(' ');
   return direct.replace(/\s+/g,' ').trim().slice(0,240);
 };
 const walk=(el,d)=>{
   if(d>maxDepth||!el||el.nodeType!==1)return;
   const rr=role(el), nm=name(el);
   const visible=!!(el.getClientRects().length);
   if(visible&&(rr||nm)){
     const ref='dw'+(++seq), sel=css(el); refs[ref]=sel;
     let line=' '.repeat(Math.min(d,20)*2)+'- '+(rr||el.tagName.toLowerCase());
     if(nm)line+=' "'+esc(nm)+'"';
     line+=' [ref='+ref+']';
     if(includeBoxes){const b=el.getBoundingClientRect();line+=' [box='+[Math.round(b.x),Math.round(b.y),Math.round(b.width),Math.round(b.height)].join(',')+']';}
     lines.push(line);
   }
   for(const child of el.children)walk(child,d+1);
 };
 walk(root,0); return {url:location.href,lines,refs};
})()`, string(targetJSON), depth, boxes)
}

func clickScript(selector, button string, double bool) string {
	sel, _ := json.Marshal(selector)
	btn, _ := json.Marshal(button)
	return fmt.Sprintf(`(() => {const el=document.querySelector(%s);if(!el)return false;el.scrollIntoView({block:'center',inline:'center'});const b=%s;const n=b==='right'?2:(b==='middle'?1:0);if(b==='left'&&!%t){el.click();return true;}const type=%t?'dblclick':(b==='right'?'contextmenu':'click');el.dispatchEvent(new MouseEvent(type,{bubbles:true,cancelable:true,button:n,buttons:1,view:window}));return true;})()`, string(sel), string(btn), double, double)
}

func fillScript(selector, text string, submit bool) string {
	sel, _ := json.Marshal(selector)
	val, _ := json.Marshal(text)
	return fmt.Sprintf(`(() => {const el=document.querySelector(%s);if(!el)return false;el.focus();const v=%s;if(el.isContentEditable){el.textContent=v}else if('value' in el){const proto=el.tagName==='TEXTAREA'?HTMLTextAreaElement.prototype:HTMLInputElement.prototype;const d=Object.getOwnPropertyDescriptor(proto,'value');if(d&&d.set)d.set.call(el,v);else el.value=v}else return false;el.dispatchEvent(new InputEvent('input',{bubbles:true,inputType:'insertText',data:v}));el.dispatchEvent(new Event('change',{bubbles:true}));if(%t){if(el.form&&el.form.requestSubmit)el.form.requestSubmit();else el.dispatchEvent(new KeyboardEvent('keydown',{key:'Enter',code:'Enter',bubbles:true}));}return true;})()`, string(sel), string(val), submit)
}

func submitScript(selector string) string {
	sel, _ := json.Marshal(selector)
	return fmt.Sprintf(`(() => {const el=document.querySelector(%s);if(!el)return false;if(el.form&&el.form.requestSubmit)el.form.requestSubmit();else el.dispatchEvent(new KeyboardEvent('keydown',{key:'Enter',code:'Enter',bubbles:true}));return true;})()`, string(sel))
}

var refRE = regexp.MustCompile(`\[ref=([^\]]+)\]`)

func refFromLine(line string) string {
	m := refRE.FindStringSubmatch(line)
	if len(m) == 2 {
		return m[1]
	}
	return ""
}

func textResult(text string, structured map[string]any) map[string]any {
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": sanitize(text, maxOutput)}}, "structuredContent": structured}
}
func trustedTextResult(text string, structured map[string]any) map[string]any {
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}, "structuredContent": structured}
}
func textJSON(v map[string]any) map[string]any {
	b, _ := json.Marshal(v)
	return textResult(string(b), v)
}
func textJSONPretty(v map[string]any) map[string]any {
	b, _ := json.MarshalIndent(v, "", "  ")
	return textResult(string(b), v)
}

var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(authorization\s*[:=]\s*bearer\s+)[A-Za-z0-9._~+/-]+=*`),
	regexp.MustCompile(`(?i)((?:cookie|set-cookie)\s*:\s*)[^\r\n]+`),
	regexp.MustCompile(`(?i)(["']?(?:access[_-]?token|refresh[_-]?token|token|password|secret|api[_-]?key)["']?\s*[:=]\s*["']?)[^"'\s,&}]+`),
}

func sanitize(s string, max int) string {
	if len(s) > max {
		s = s[:max]
	}
	lower := strings.ToLower(s)
	if !strings.Contains(lower, "authorization") &&
		!strings.Contains(lower, "cookie") &&
		!strings.Contains(lower, "token") &&
		!strings.Contains(lower, "password") &&
		!strings.Contains(lower, "secret") &&
		!strings.Contains(lower, "api_key") &&
		!strings.Contains(lower, "api-key") {
		return s
	}
	for _, re := range secretPatterns {
		s = re.ReplaceAllString(s, "${1}[REDACTED]")
	}
	return s
}

func sanitizeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return sanitize(raw, 4096)
	}
	u.User = nil
	q := u.Query()
	for key := range q {
		l := strings.ToLower(key)
		if strings.Contains(l, "token") || strings.Contains(l, "key") || strings.Contains(l, "secret") || strings.Contains(l, "password") {
			q.Set(key, "[REDACTED]")
		}
	}
	u.RawQuery = q.Encode()
	return sanitize(u.String(), 4096)
}
func uuidLike() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
func normalizeLevel(v string) string {
	v = strings.ToLower(v)
	if v == "warning" {
		return "warning"
	}
	if v == "error" {
		return "error"
	}
	if v == "debug" {
		return "debug"
	}
	return "info"
}
func levelRank(v string) int {
	switch normalizeLevel(v) {
	case "error":
		return 0
	case "warning":
		return 1
	case "info":
		return 2
	default:
		return 3
	}
}
func isStaticResource(kind, raw string) bool {
	k := strings.ToLower(kind)
	if k == "image" || k == "font" || k == "stylesheet" {
		return true
	}
	l := strings.ToLower(raw)
	return strings.HasSuffix(l, ".png") || strings.HasSuffix(l, ".jpg") || strings.HasSuffix(l, ".jpeg") || strings.HasSuffix(l, ".gif") || strings.HasSuffix(l, ".svg") || strings.HasSuffix(l, ".css") || strings.HasSuffix(l, ".woff") || strings.HasSuffix(l, ".woff2")
}
func tabsState(infos []*target.Info) map[string]any {
	tabs := make([]map[string]any, 0, len(infos))
	for i, x := range infos {
		tabs = append(tabs, map[string]any{"index": i, "target_id": x.TargetID, "title": sanitize(x.Title, 512), "url": sanitizeURL(x.URL)})
	}
	return map[string]any{"tabs": tabs}
}
func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

var _ = os.Getenv
