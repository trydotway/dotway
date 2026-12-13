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
		raw, _ := json.MarshalIndent(m.SnapshotMap(), "", "  ")
		return textResult(string(raw)), nil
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
		m, err := policy.Global()
		if err != nil {
			return nil, err
		}
		if err := m.Set(key, value); err != nil {
			return nil, err
		}
		return textResult(fmt.Sprintf("Updated config value %s", key)), nil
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
