package policy

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// T065: synthetic credential shapes that appear in command lines, process
// listings and error text. All values are inert fixtures.
func TestRedactCredentialForms(t *testing.T) {
	cases := []struct {
		name    string
		input   string
		secrets []string
	}{
		{"authorization bearer header", `curl -H "Authorization: Bearer SYNTH_BEARER_A1" https://api.example.invalid`, []string{"SYNTH_BEARER_A1"}},
		{"authorization basic header", `Authorization: Basic U1lOVEhfQkFTSUNfQTI6eA==`, []string{"U1lOVEhfQkFTSUNfQTI6eA=="}},
		{"json password", `{"user":"synthetic","password":"SYNTH_PW_A3"}`, []string{"SYNTH_PW_A3"}},
		{"quoted api key", `{'api_key': 'SYNTH_KEY_A4'}`, []string{"SYNTH_KEY_A4"}},
		{"long flag with space", `tool --token SYNTH_TOK_A5 --verbose`, []string{"SYNTH_TOK_A5"}},
		{"client secret assignment", `client_secret=SYNTH_CS_A6`, []string{"SYNTH_CS_A6"}},
		{"retained forms", `password=SYNTH_PW_A7 token: SYNTH_TOK_A8 bearer SYNTH_B_A9 https://user:SYNTH_URLPW_A10@host.example.invalid/`, []string{"SYNTH_PW_A7", "SYNTH_TOK_A8", "SYNTH_B_A9", "SYNTH_URLPW_A10"}},
		{"private key block", "-----BEGIN OPENSSH PRIVATE KEY-----\nSYNTH_KEY_BODY_A11\n-----END OPENSSH PRIVATE KEY-----", []string{"SYNTH_KEY_BODY_A11"}}, // gitleaks:allow
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Redact(tc.input)
			for _, secret := range tc.secrets {
				if strings.Contains(got, secret) {
					t.Fatalf("secret %q leaked: %q", secret, got)
				}
			}
			if !strings.Contains(got, "[REDACTED]") {
				t.Fatalf("no redaction marker: %q", got)
			}
		})
	}
}

func TestRedactKeepsOrdinaryText(t *testing.T) {
	for _, input := range []string{
		"secretary: Alice",
		"go test ./internal/tokenizer --run TestTokens",
		"run basic diagnostics --verbose",
		"/home/synthetic/project/token_test.go:12: ok",
		"bytes=4096 lines=12",
	} {
		if got := Redact(input); got != input {
			t.Fatalf("ordinary text changed: %q -> %q", input, got)
		}
	}
}

func TestRedactBoundsOutputAsValidUTF8(t *testing.T) {
	// The odd ASCII prefix makes byte 1024 fall inside a two-byte rune.
	got := Redact("a" + strings.Repeat("é", 2000))
	if !utf8.ValidString(got) {
		t.Fatal("bounded redaction split a UTF-8 sequence")
	}
	if !strings.HasSuffix(got, "[bounded]") || len(got) > 1024+len("[bounded]") {
		t.Fatalf("unexpected bounded length %d", len(got))
	}
}

func TestAuditDetailsAreDeterministicAndBounded(t *testing.T) {
	details := map[string]any{}
	for i := 0; i < 40; i++ {
		details[fmt.Sprintf("field_%02d", i)] = i
	}
	first, _ := json.Marshal(sanitize(details, 0))
	for i := 0; i < 20; i++ {
		again, _ := json.Marshal(sanitize(details, 0))
		if string(again) != string(first) {
			t.Fatal("wide audit details are retained non-deterministically")
		}
	}
	var kept map[string]any
	if err := json.Unmarshal(first, &kept); err != nil {
		t.Fatal(err)
	}
	if len(kept) != 32 {
		t.Fatalf("kept %d fields", len(kept))
	}
	if _, ok := kept["field_00"]; !ok {
		t.Fatal("expected the lexicographically first fields to be retained")
	}
	if _, ok := kept["field_39"]; ok {
		t.Fatal("expected trailing fields to be dropped")
	}
}

// Audit previews remain bounded even when the input is a long table.
func TestRedactBoundIsHelperWide(t *testing.T) {
	table := strings.Repeat("1234 1 2048 0.0 synthetic synthetic --flag\n", 100)
	if got := Redact(table); len(got) > 1024+len("[bounded]") {
		t.Fatalf("Redact no longer bounds preview input (len=%d)", len(got))
	}
}
