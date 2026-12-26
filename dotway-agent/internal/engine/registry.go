package engine

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"dotway.dev/agent/internal/contracts"
	"dotway.dev/agent/internal/policy"
)

type Handler func(context.Context, map[string]any) (any, error)

type CallRecord struct {
	Tool       string    `json:"tool"`
	At         time.Time `json:"at"`
	DurationMS float64   `json:"duration_ms"`
	Success    bool      `json:"success"`
}

type Registry struct {
	mu         sync.RWMutex
	handlers   map[string]Handler
	defs       map[string]contracts.Tool
	usage      map[string]uint64
	recent     []CallRecord
	recentNext int
}

func NewRegistry() (*Registry, error) {
	g, err := contracts.LoadGolden()
	if err != nil {
		return nil, err
	}
	r := &Registry{handlers: map[string]Handler{}, defs: map[string]contracts.Tool{}, usage: map[string]uint64{}}
	for _, def := range g.Tools {
		def.Description = dotwayRuntimeDescription(def.Description)
		switch def.Name {
		case "screen.get_latest":
			def.Description = "Return a recent PNG for the calling actor. Capture a fresh frame when no eligible cached frame exists."
		case "screen.watch_changes":
			def.Description = "Set the frame refresh interval for the calling actor's screen.get_latest polls."
		}
		r.defs[def.Name] = def
	}
	conditional, err := contracts.LoadConditional()
	if err != nil {
		return nil, err
	}
	for _, def := range conditional {
		def.Description = dotwayRuntimeDescription(def.Description)
		r.defs[def.Name] = def
	}
	for _, def := range contracts.ComputerExtensions() {
		r.defs[def.Name] = def
	}
	return r, nil
}

var runtimeBrandReplacer = strings.NewReplacer(
	"Desktop Commander", "Dotway",
	"DesktopCommander", "Dotway",
	"DOTB MCP", "Dotway",
	"DOTB X-Ray", "Dotway X-Ray",
	"DOTB privileged", "Dotway privileged",
	"use DOTB MCP", "use Dotway",
	"use Desktop Commander", "use Dotway",
	"DC:", "Dotway:",
	"DOTB OUTPUT CONTRACT", "Dotway output contract",
)

func dotwayRuntimeDescription(description string) string {
	return runtimeBrandReplacer.Replace(description)
}

func (r *Registry) Register(name string, h Handler) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.defs[name]; !ok {
		return fmt.Errorf("tool %q is not in golden contract", name)
	}
	r.handlers[name] = h
	return nil
}

func (r *Registry) Tools() []contracts.Tool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]contracts.Tool, 0, len(r.handlers))
	for name := range r.handlers {
		out = append(out, r.defs[name])
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (r *Registry) Call(ctx context.Context, name string, args map[string]any) (any, error) {
	r.mu.RLock()
	h := r.handlers[name]
	r.mu.RUnlock()
	if h == nil {
		return nil, fmt.Errorf("tool not implemented: %s", name)
	}
	if args == nil {
		args = map[string]any{}
	}
	start := time.Now()
	result, err := h(ctx, args)
	rec := CallRecord{Tool: name, At: start.UTC(), DurationMS: float64(time.Since(start).Microseconds()) / 1000, Success: err == nil && !failedToolResult(result)}
	r.record(rec)

	if mgr, auditErr := policy.Global(); auditErr == nil {
		outcome := "success"
		if !rec.Success {
			outcome = "error"
		}
		meta := ExecutionMetaFromContext(ctx)
		mgr.Audit("tool.call", outcome, map[string]any{
			"correlation_id": meta.CorrelationID, "job_id": meta.JobID, "actor": meta.Actor, "device_id": meta.DeviceID,
			"tool":        name,
			"duration_ms": rec.DurationMS,
		})
		if (name == "desktop.use" || name == "desktop.act") && err == nil {
			auditDesktopResult(mgr, result)
		}
	}
	return result, err
}

// desktopActAuditKinds maps the action names of desktop.act to audit kinds.
var desktopActAuditKinds = map[string]string{"double_click": "click", "right_click": "click", "click_control": "click",
	"press": "key", "wait": "wait_for", "zoom": "observe"}

func auditDesktopResult(manager *policy.Manager, result any) {
	native, _ := result.(map[string]any)
	structured, _ := native["structuredContent"].(map[string]any)
	mode, _ := structured["scope_mode"].(string)
	receipts, _ := structured["receipts"].([]map[string]any)
	for _, receipt := range receipts {
		action, _ := receipt["type"].(string)
		if kind, ok := desktopActAuditKinds[action]; ok {
			action = kind
		}
		phase, _ := receipt["phase"].(string)
		scopeID, _ := receipt["scope_id"].(string)
		effect, _ := receipt["effect_dispatched"].(bool)
		finished, _ := receipt["finished_at"].(string)
		at, _ := time.Parse(time.RFC3339Nano, finished)
		manager.AuditDesktopAction(action, phase, scopeID, mode, effect, at)
	}
}

func (r *Registry) Usage() map[string]uint64 {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]uint64, len(r.usage))
	for k, v := range r.usage {
		out[k] = v
	}
	return out
}

func (r *Registry) Recent(max int, tool string, since time.Time) []CallRecord {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if max <= 0 || max > 1000 {
		max = 50
	}
	out := make([]CallRecord, 0, max)
	for i := 0; i < len(r.recent) && len(out) < max; i++ {
		index := (r.recentNext - 1 - i + len(r.recent)) % len(r.recent)
		rec := r.recent[index]
		if tool != "" && rec.Tool != tool {
			continue
		}
		if !since.IsZero() && rec.At.Before(since) {
			continue
		}
		out = append(out, rec)
	}
	return out
}

func (r *Registry) record(rec CallRecord) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.usage[rec.Tool]++
	if len(r.recent) < 1000 {
		r.recent = append(r.recent, rec)
		r.recentNext = len(r.recent) % 1000
	} else {
		r.recent[r.recentNext] = rec
		r.recentNext = (r.recentNext + 1) % 1000
	}
}

// A tool may retain a partial execution receipt in an MCP error result.
// Such a response must not be counted or audited as a successful call.
func failedToolResult(result any) bool {
	object, ok := result.(map[string]any)
	if !ok {
		return false
	}
	failed, _ := object["isError"].(bool)
	return failed
}
