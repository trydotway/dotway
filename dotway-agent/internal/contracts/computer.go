package contracts

// ComputerExtensions contains opt-in Dotway tools outside the frozen legacy
// manifest. The registry advertises them when local computer use is enabled.
func ComputerExtensions() []Tool {
	textField := map[string]any{"text": map[string]any{"type": "string", "maxLength": 65536}}
	return []Tool{
		DesktopActTool(),
		desktopTool("desktop.use", "Run 1-8 guarded desktop actions, then return per-action dispatch receipts and a final window screenshot. Stops on focus drift or failure; failed input may have an unknown outcome. No automatic replay. contract 2 adds activate, key, move, scroll, drag, invoke, wait_for, verify and list_windows, per-action application-scope checks, settle after input, image-space coordinates and receipt phases; only blocked_before_send is retryable.", map[string]any{
			"actions": map[string]any{"type": "array", "minItems": 1, "maxItems": 16, "description": "Contract 1 allows 8 and contract 2 allows 16 ordered operations. Contract 2 types: activate (exactly one of app, window_id or scope_id), open (app, optional expect_title), key (keys), type (text), click, move and scroll (x, y, optional space), drag (from, to, optional steps and hold_ms; keep endpoints at least 24 screen pixels apart, shorter drags are flagged short_drag), invoke (element_ref), wait_for (condition, timeout_ms), observe (mode), verify (condition) and list_windows (visible top-level windows with window_id, title and pid, to activate an exact window). Contract 1 only: wait (expect_title) and draw (2-64 [x,y] points); in contract 2 use wait_for with {\"title_contains\": \"...\"}. space image maps x/y through the latest observation of the same window taken at the start of this batch or inside it; after other changes add an observe or use space screen.", "items": map[string]any{"type": "object", "properties": map[string]any{
				"type":         map[string]any{"type": "string", "enum": []string{"open", "wait", "click", "type", "draw", "observe", "activate", "key", "move", "scroll", "drag", "wait_for", "verify", "invoke", "list_windows"}},
				"target":       map[string]any{"type": "string"},
				"expect_title": map[string]any{"type": "string"},
				"x":            map[string]any{"type": "integer"}, "y": map[string]any{"type": "integer"},
				"button": map[string]any{"type": "string", "enum": []string{"left", "right"}},
				"double": map[string]any{"type": "boolean"}, "text": map[string]any{"type": "string"},
				"points":             map[string]any{"type": "array", "minItems": 2, "maxItems": 64, "items": map[string]any{"type": "array", "minItems": 2, "maxItems": 2, "items": map[string]any{"type": "integer"}}},
				"keys":               map[string]any{"type": "string", "maxLength": 64, "description": "Contract 2 key or chord, for example enter, tab, escape, ctrl+t, f12."},
				"repeat":             map[string]any{"type": "integer", "minimum": 1, "maximum": 100},
				"platform_shortcuts": map[string]any{"type": "boolean", "description": "Contract 2: translate Ctrl to Command on macOS only when true."},
				"newline":            map[string]any{"type": "string", "enum": []string{"enter", "literal"}},
				"tab":                map[string]any{"type": "string", "enum": []string{"key", "literal"}},
				"commit":             map[string]any{"type": "string", "enum": []string{"none", "enter", "tab"}},
				"space":              map[string]any{"type": "string", "enum": []string{"screen", "image"}},
				"count":              map[string]any{"type": "integer", "minimum": 1, "maximum": 3},
				"dx":                 map[string]any{"type": "integer", "minimum": -120, "maximum": 120},
				"dy":                 map[string]any{"type": "integer", "minimum": -120, "maximum": 120},
				"hold_ms":            map[string]any{"type": "integer", "minimum": 0, "maximum": 500},
				"element_ref":        map[string]any{"type": "string", "minLength": 32, "maxLength": 32},
				"modifiers":          map[string]any{"type": "array", "maxItems": 4, "items": map[string]any{"type": "string"}},
				"from":               map[string]any{"type": "array", "minItems": 2, "maxItems": 2, "items": map[string]any{"type": "integer"}},
				"to":                 map[string]any{"type": "array", "minItems": 2, "maxItems": 2, "items": map[string]any{"type": "integer"}},
				"steps":              map[string]any{"type": "integer", "minimum": 2, "maximum": 64},
				"app":                map[string]any{"type": "string", "maxLength": 128, "description": "Installed application name, never a path."},
				"window_id":          map[string]any{"type": "string", "minLength": 32, "maxLength": 32},
				"scope_id":           map[string]any{"type": "string", "minLength": 32, "maxLength": 32},
				"condition":          map[string]any{"type": "object", "description": "Exactly one key. wait_for: {\"title_contains\": \"text\"}, {\"window_in_scope\": true}, {\"window_change\": true}, {\"region_stable\": true} (no rect; waits until the in-scope window stops changing), {\"region_change\": {\"rect\": {x, y, width, height}}} or {\"text_in_region\": {rect, element_ref, text}}. verify: title_contains, {\"window_in_scope\": true}, {\"region_changed\": {\"rect\": {...}}}, {\"image_hash_differs\": {\"hash\": \"...\"}}, value_equals or value_matches by element_ref, or {\"file_exists\": {path, min_bytes}}. File paths must be inside locally approved roots. Text wait requires a current scoped element inside rect and a semantic value provider."},
				"timeout_ms":         map[string]any{"type": "integer", "minimum": 100, "maximum": 30000},
				"mode":               map[string]any{"type": "string", "enum": []string{"none", "thumb", "region", "window", "full", "delta"}},
				"max_edge":           map[string]any{"type": "integer", "minimum": 128, "maximum": 4096},
				"format":             map[string]any{"type": "string", "enum": []string{"jpeg", "png"}},
				"region":             map[string]any{"type": "object", "description": "x, y, width, height for observe mode region."},
				"settle":             map[string]any{"type": "object", "description": "min_ms, stable_ms, timeout_ms (0 disables). stable_ms 0 only waits min_ms, for games and endless animation."},
				"verify":             map[string]any{"type": "object", "description": "Condition checked after settle; verify_failed stops the batch."},
			}, "required": []string{"type"}, "additionalProperties": false}},
			"contract":       map[string]any{"type": "integer", "minimum": 1, "maximum": 2, "default": 1, "description": "2 enables scope-checked keys, settle, verify, image-space coordinates and truthful receipt phases."},
			"expected_scope": map[string]any{"type": "string", "minLength": 32, "maxLength": 32, "description": "Contract 2: application scope_id from a prior observation."},
			"settle":         map[string]any{"type": "object", "description": "Contract 2 default settle: min_ms, stable_ms, timeout_ms."},
			"observe":        map[string]any{"type": "object", "description": "Contract 2 final observation: mode none|thumb|region|window|full|delta, max_edge, format jpeg|png, region."},
			"timeout_ms":     map[string]any{"type": "integer", "minimum": 100, "maximum": 30000, "default": 10000},
			"expected_epoch": map[string]any{"type": "integer", "minimum": 0, "maximum": 2147483647, "description": "Require this local Dotway input generation before the batch. Does not detect external user or application changes."},
			"expected_window": map[string]any{"type": "object", "description": "Require title and bounds and, when returned, window_id from the prior observation. Best-effort focus guard, not an atomic input guarantee.", "properties": map[string]any{
				"title":     map[string]any{"type": "string", "maxLength": 1024},
				"window_id": map[string]any{"type": "string", "minLength": 32, "maxLength": 32, "description": "Optional process-scoped identity from the observed window; not a target selector."},
				"x":         map[string]any{"type": "integer"}, "y": map[string]any{"type": "integer"},
				"width": map[string]any{"type": "integer", "minimum": 1}, "height": map[string]any{"type": "integer", "minimum": 1},
			}, "required": []string{"title", "x", "y", "width", "height"}, "additionalProperties": false},
		}, []string{"actions"}, false),
		desktopTool("desktop.find_elements", "Observe bounded semantic elements in the current approved application when a native provider is available.", desktopSemanticQuerySchema(), nil, true),
		desktopTool("desktop.read_value", "Read the value of a current same-scope semantic element.", map[string]any{
			"element_ref": map[string]any{"type": "string", "minLength": 32, "maxLength": 32},
		}, []string{"element_ref"}, true),
		desktopTool("desktop.capabilities", "Report the current desktop capability, scope mode and unavailable reason.", nil, nil, true),
		desktopTool("screen.get_displays", "Return the bounds and IDs of the active desktop displays.", nil, nil, true),
		desktopTool("desktop.read_clipboard", "Read plain UTF-8 text from the current desktop clipboard.", nil, nil, true),
		desktopTool("desktop.write_clipboard", "Replace the current desktop clipboard with plain UTF-8 text.", textField, []string{"text"}, false),
	}
}

func desktopTool(name, description string, properties map[string]any, required []string, readOnly bool) Tool {
	if required == nil {
		required = []string{}
	}
	if properties == nil {
		properties = map[string]any{}
	}
	return Tool{
		Name:        name,
		Description: description,
		InputSchema: map[string]any{
			"type": "object", "properties": properties, "required": required, "additionalProperties": false,
		},
		Annotations: map[string]any{
			"readOnlyHint": readOnly, "destructiveHint": !readOnly, "openWorldHint": false,
		},
	}
}

func desktopSemanticQuerySchema() map[string]any {
	return map[string]any{
		"role":          map[string]any{"type": "string", "minLength": 1, "maxLength": 256},
		"name":          map[string]any{"type": "string", "minLength": 1, "maxLength": 256},
		"automation_id": map[string]any{"type": "string", "minLength": 1, "maxLength": 256},
		"max_depth":     map[string]any{"type": "integer", "minimum": 1, "maximum": 16},
		"limit":         map[string]any{"type": "integer", "minimum": 1, "maximum": 64},
	}
}
