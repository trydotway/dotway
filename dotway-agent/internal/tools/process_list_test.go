package tools

import (
	"fmt"
	"strings"
	"testing"
)

func TestProcessListResultPreservesAllSanitizedRows(t *testing.T) {
	for _, format := range []struct {
		name, header, ordinary, sensitive, redacted, separator string
	}{
		{"unix", "PID PPID RSS %CPU COMMAND COMMAND", "%d 1 2048 0.0 synthetic synthetic --neutral", "%d 1 2048 0.0 synthetic synthetic --token SYNTH_LAST", "%d 1 2048 0.0 synthetic synthetic [REDACTED]", "\n"},
		{"windows", `"Image Name","PID","Session Name","Session#","Mem Usage"`, `"synthetic.exe","%d","Console","1","1,024 K"`, `"token=SYNTH_LAST","%d","Console","1","1,024 K"`, `"[REDACTED]","%d","Console","1","1,024 K"`, "\r\n"},
	} {
		t.Run(format.name, func(t *testing.T) {
			rows := []string{format.header}
			for pid := 100; pid < 220; pid++ {
				rows = append(rows, fmt.Sprintf(format.ordinary, pid))
			}
			last := fmt.Sprintf(format.sensitive, 220)
			raw := strings.Join(append(rows, last), format.separator) + format.separator
			want := strings.Join(append(rows, fmt.Sprintf(format.redacted, 220)), format.separator)
			if len(raw) <= 1024 || len(raw) > maxResponseBytes {
				t.Fatal("fixture must exceed the audit preview and fit the response budget")
			}
			got, err := processListResult([]byte(raw))
			if err != nil {
				t.Fatal(err)
			}
			content := got.(map[string]any)["content"].([]any)
			item := content[0].(map[string]any)
			if len(content) != 1 || item["type"] != "text" || item["text"] != want {
				t.Fatal("process-list reply changed shape, lost rows or failed to redact the last row")
			}
		})
	}
}

func TestProcessListResultRefusesIncompleteResponse(t *testing.T) {
	for _, tc := range []struct {
		name, raw, reason string
	}{
		{"oversize input", strings.Repeat("x", maxResponseBytes+1), "exceeds response budget"},
		{"oversize sanitized payload", strings.Repeat("token=a ", maxResponseBytes/8), "exceeds response budget after redaction"},
		{"private key suppression", "PID COMMAND\n109 -----BEGIN OPENSSH PRIVATE KEY-----\n110 SYNTH_KEY_BODY", "cannot be returned in full"}, // gitleaks:allow
		{"cross-row suppression", "PID COMMAND\n109 authorization:\n110 synthetic-next-row", "cannot be returned in full"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := processListResult([]byte(tc.raw))
			if got != nil || err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("expected a safe error without a partial result, got %v", err)
			}
		})
	}
}
