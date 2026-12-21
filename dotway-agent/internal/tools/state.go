package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"dotway.dev/agent/internal/engine"
	"dotway.dev/agent/internal/policy"
)

func registerState(r *engine.Registry) {
	_ = r.Register("get_config", func(context.Context, map[string]any) (any, error) {
		m, err := policy.Global()
		if err != nil {
			return nil, err
		}
		snapshot := m.SnapshotMap()
		raw, _ := json.MarshalIndent(snapshot, "", "  ")
		return map[string]any{
			"content":           []any{map[string]any{"type": "text", "text": string(raw)}},
			"structuredContent": snapshot,
		}, nil
	})
	_ = r.Register("set_config_value", func(_ context.Context, args map[string]any) (any, error) {
		key, err := strArg(args, "key")
		if err != nil {
			return nil, err
		}
		value, exists := args["value"]
		if !exists {
			return nil, fmt.Errorf("missing value")
		}
		expectedRevision := optString(args, "expectedRevision", "")
		m, err := policy.Global()
		if err != nil {
			return nil, err
		}
		revision, err := m.SetIfRevision(key, value, expectedRevision)
		if err != nil {
			return nil, err
		}
		structured := map[string]any{"key": key, "revision": revision}
		return map[string]any{
			"content":           []any{map[string]any{"type": "text", "text": fmt.Sprintf("Updated config value %s at %s", key, revision)}},
			"structuredContent": structured,
		}, nil
	})
	_ = r.Register("get_usage_stats", func(context.Context, map[string]any) (any, error) {
		usage := r.Usage()
		keys := make([]string, 0, len(usage))
		for k := range usage {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var b strings.Builder
		var total uint64
		for _, k := range keys {
			fmt.Fprintf(&b, "%s: %d\n", k, usage[k])
			total += usage[k]
		}
		if len(keys) == 0 {
			return textResult("No tool usage recorded."), nil
		}
		fmt.Fprintf(&b, "total: %d", total)
		return textResult(strings.TrimSpace(b.String())), nil
	})
	_ = r.Register("get_recent_tool_calls", func(_ context.Context, args map[string]any) (any, error) {
		max := intArg(args, "maxResults", 50)
		tool := optString(args, "toolName", "")
		var since time.Time
		if raw := optString(args, "since", ""); raw != "" {
			since, _ = time.Parse(time.RFC3339, raw)
		}
		recs := r.Recent(max, tool, since)
		raw, _ := json.MarshalIndent(recs, "", "  ")
		return textResult(string(raw)), nil
	})
}
