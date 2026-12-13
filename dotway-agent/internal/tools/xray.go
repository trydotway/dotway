package tools

import (
	"context"
	"fmt"

	"dotway.dev/agent/internal/engine"
	"dotway.dev/agent/internal/xray"
)

func registerXray(r *engine.Registry) error {
	cfg, err := xray.ConfigFromEnv()
	if err != nil {
		return err
	}
	if !cfg.Enabled {
		return nil
	}
	xr := xray.New(cfg)
	read := map[string]engine.Handler{
		"browser.snapshot": func(ctx context.Context, args map[string]any) (any, error) {
			return xr.Snapshot(ctx, optString(args, "target", ""), intArg(args, "depth", 20), boolArg(args, "boxes", false))
		},
		"browser.find": func(ctx context.Context, args map[string]any) (any, error) {
			q, err := strArg(args, "query")
			if err != nil {
				return nil, err
			}
			return xr.Find(ctx, q, intArg(args, "limit", 20), boolArg(args, "refresh", false))
		},
		"browser.inspect": func(ctx context.Context, args map[string]any) (any, error) {
			ref, err := strArg(args, "ref")
			if err != nil {
				return nil, err
			}
			return xr.Inspect(ctx, ref, boolArg(args, "refresh", false))
		},
		"browser.console": func(_ context.Context, args map[string]any) (any, error) {
			return xr.Console(optString(args, "level", "info"), boolArg(args, "all", false)), nil
		},
		"browser.network": func(_ context.Context, args map[string]any) (any, error) {
			return xr.Network(boolArg(args, "include_static", false), optString(args, "filter", "")), nil
		},
	}
	for name, h := range read {
		if err := r.Register(name, h); err != nil {
			return err
		}
	}
	if !cfg.WriteEnabled {
		return nil
	}
	write := map[string]engine.Handler{
		"browser.session": func(ctx context.Context, args map[string]any) (any, error) {
			action, err := strArg(args, "action")
			if err != nil {
				return nil, err
			}
			return xr.Session(action, optString(args, "session_id", ""), actorFromContext(ctx))
		},
		"browser.navigate": func(ctx context.Context, args map[string]any) (any, error) {
			u, err := strArg(args, "url")
			if err != nil {
				return nil, err
			}
			return xr.Navigate(ctx, u, optString(args, "session_id", ""), actorFromContext(ctx))
		},
		"browser.click": func(ctx context.Context, args map[string]any) (any, error) {
			ref, err := strArg(args, "ref")
			if err != nil {
				return nil, err
			}
			return xr.Click(ctx, ref, optString(args, "element", ""), optString(args, "button", "left"), boolArg(args, "double", false), optString(args, "session_id", ""), actorFromContext(ctx))
		},
		"browser.fill": func(ctx context.Context, args map[string]any) (any, error) {
			ref, err := strArg(args, "ref")
			if err != nil {
				return nil, err
			}
			text, ok := args["text"].(string)
			if !ok {
				return nil, fmt.Errorf("invalid text")
			}
			return xr.Fill(ctx, ref, optString(args, "element", ""), text, boolArg(args, "submit", false), boolArg(args, "slowly", false), optString(args, "session_id", ""), actorFromContext(ctx))
		},
		"browser.tabs": func(ctx context.Context, args map[string]any) (any, error) {
			action, err := strArg(args, "action")
			if err != nil {
				return nil, err
			}
			return xr.Tabs(ctx, action, intArg(args, "index", -1), optString(args, "url", ""), optString(args, "session_id", ""), actorFromContext(ctx))
		},
	}
	for name, h := range write {
		if err := r.Register(name, h); err != nil {
			return err
		}
	}
	return nil
}

func actorFromContext(ctx context.Context) string {
	meta := engine.ExecutionMetaFromContext(ctx)
	if meta.Actor == "" {
		return "local"
	}
	return meta.Actor
}

func boolArg(args map[string]any, key string, def bool) bool {
	if v, ok := args[key].(bool); ok {
		return v
	}
	return def
}
