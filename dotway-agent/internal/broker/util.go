package broker

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func parseMillis(raw string) (time.Time, error) {
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	return time.UnixMilli(n), nil
}

func validNonce(v string) bool {
	if len(v) < 16 || len(v) > 96 {
		return false
	}
	for _, r := range v {
		if !((r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func truncate(v string, max int) string {
	if len(v) <= max {
		return v
	}
	return v[:max]
}

func formatResult(result RunResult) map[string]any {
	lines := []string{"exit_code=" + nullableInt(result.ExitCode)}
	if result.Signal != nil && *result.Signal != "" {
		lines = append(lines, "signal="+*result.Signal)
	}
	if result.TimedOut {
		lines = append(lines, "timed_out=true")
	}
	if result.Truncated {
		lines = append(lines, "truncated=true")
	}
	if result.Stdout != "" {
		lines = append(lines, result.Stdout)
	}
	if result.Stderr != "" {
		lines = append(lines, "[stderr]\n"+result.Stderr)
	}
	return map[string]any{
		"content": []any{map[string]any{"type": "text", "text": strings.Join(lines, "\n")}},
		"structuredContent": map[string]any{
			"exit_code": result.ExitCode, "signal": result.Signal, "timed_out": result.TimedOut,
			"truncated": result.Truncated, "stdout_bytes": result.StdoutBytes, "stderr_bytes": result.StderrBytes,
			"correlation_id": result.Context.CorrelationID, "job_id": result.Context.JobID,
			"restriction_profile": result.RestrictionProfile,
		},
	}
}

func nullableInt(v *int) string {
	if v == nil {
		return "null"
	}
	return strconv.Itoa(*v)
}

func decodeBrokerResponse(resp *http.Response) (RunResult, error) {
	var payload struct {
		OK     bool      `json:"ok"`
		Result RunResult `json:"result"`
		Error  string    `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return RunResult{}, errors.New("invalid privileged broker response")
	}
	if resp.StatusCode != http.StatusOK || !payload.OK {
		if payload.Error == "" {
			payload.Error = "privileged broker request failed"
		}
		return RunResult{}, errors.New(payload.Error)
	}
	return payload.Result, nil
}
