package tools

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
)

func textResult(text string) map[string]any {
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}}
}

func strArg(args map[string]any, key string) (string, error) {
	v, ok := args[key]
	if !ok {
		return "", fmt.Errorf("missing %s", key)
	}
	s, ok := v.(string)
	if !ok || s == "" {
		return "", fmt.Errorf("invalid %s", key)
	}
	return s, nil
}

func optString(args map[string]any, key, def string) string {
	if s, ok := args[key].(string); ok && s != "" {
		return s
	}
	return def
}

func intArg(args map[string]any, key string, def int) int {
	switch v := args[key].(type) {
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			return int(v)
		}
	case int:
		return v
	case jsonNumber:
		if n, err := strconv.Atoi(string(v)); err == nil {
			return n
		}
	}
	return def
}

type jsonNumber string

func strictPositiveInt(args map[string]any, key string, def int) (int, error) {
	value, ok := args[key]
	if !ok {
		return def, nil
	}
	n := 0
	switch v := value.(type) {
	case int:
		n = v
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v != math.Trunc(v) || v > 1_000_000 {
			return 0, fmt.Errorf("%s must be a positive integer", key)
		}
		n = int(v)
	case json.Number:
		x, err := v.Int64()
		if err != nil || x > 1_000_000 {
			return 0, fmt.Errorf("%s must be a positive integer", key)
		}
		n = int(x)
	default:
		return 0, fmt.Errorf("%s must be a positive integer", key)
	}
	if n < 1 || n > 1_000_000 {
		return 0, fmt.Errorf("%s must be a positive integer", key)
	}
	return n, nil
}
