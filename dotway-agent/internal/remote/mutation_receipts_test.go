package remote

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dotway.dev/agent/internal/engine"
)

func mutationReceiptFixture(t *testing.T, handler engine.Handler) (*session, *atomic.Int32) {
	t.Helper()
	registry, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	calls := &atomic.Int32{}
	if err = registry.Register("desktop.use", func(ctx context.Context, args map[string]any) (any, error) {
		calls.Add(1)
		return handler(ctx, args)
	}); err != nil {
		t.Fatal(err)
	}
	runner := &Runner{identity: Identity{DeviceID: "pcfixture"}, registry: registry}
	return &session{runner: runner}, calls
}

func mutationFrame(key string, args map[string]any) Frame {
	return Frame{
		Actor:          "alice",
		BoundDevice:    "pcfixture",
		IdempotencyKey: key,
		Grants:         []string{GrantComputerUse},
		Payload: map[string]any{
			"name":      "desktop.use",
			"arguments": args,
		},
	}
}

func receiptCode(result map[string]any) string {
	structured, _ := result["structuredContent"].(map[string]any)
	code, _ := structured["code"].(string)
	return code
}

func TestSpec009ConcurrentMutationUsesOneEffectAndReplaysReceipt(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	s, calls := mutationReceiptFixture(t, func(context.Context, map[string]any) (any, error) {
		once.Do(func() { close(entered) })
		<-release
		return map[string]any{
			"content": []any{map[string]any{"type": "image", "data": "SECRET-PIXELS"}},
			"structuredContent": map[string]any{
				"status": "ready", "completed": 1, "state_epoch": 7,
				"receipts": []map[string]any{{
					"index": 1, "type": "type", "phase": "settled",
					"input_dispatched": true, "effect_dispatched": true,
					"typed_text": "SECRET-TYPED-TEXT", "hash": "abc123",
				}},
			},
		}, nil
	})
	frame := mutationFrame(strings.Repeat("a", 64), map[string]any{"actions": []any{map[string]any{"type": "key", "keys": "left"}}})
	const callers = 100
	start := make(chan struct{})
	results := make(chan map[string]any, callers)
	var wg sync.WaitGroup
	wg.Add(callers)
	for i := 0; i < callers; i++ {
		go func() {
			defer wg.Done()
			<-start
			results <- s.invokeWithReceipt(context.Background(), frame)
		}()
	}
	close(start)
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("mutation leader did not start")
	}
	time.Sleep(20 * time.Millisecond)
	if calls.Load() != 1 {
		t.Fatalf("concurrent mutation invoked handler %d times before release", calls.Load())
	}
	close(release)
	wg.Wait()
	close(results)
	if calls.Load() != 1 {
		t.Fatalf("concurrent mutation invoked handler %d times", calls.Load())
	}
	recovered := 0
	for result := range results {
		structured, _ := result["structuredContent"].(map[string]any)
		if structured["receipt_recovered"] == true {
			recovered++
		}
	}
	if recovered != callers-1 {
		t.Fatalf("recovered followers=%d, want %d", recovered, callers-1)
	}
}

func TestSpec009HundredLostResponsesRecoverWithoutDuplicateInput(t *testing.T) {
	s, calls := mutationReceiptFixture(t, func(_ context.Context, args map[string]any) (any, error) {
		return map[string]any{
			"content": []any{
				map[string]any{"type": "image", "data": "SECRET-IMAGE-BYTES"},
				map[string]any{"type": "text", "text": "SECRET-CLIPBOARD-OR-TYPED-TEXT"},
			},
			"structuredContent": map[string]any{
				"status": "ready", "completed": 1, "verified": 1,
				"receipts": []map[string]any{{
					"index": 1, "type": "key", "phase": "settled",
					"input_dispatched": true, "effect_dispatched": true,
					"typed_text": "SECRET-ARGUMENT", "finished_at": time.Now().UTC().Format(time.RFC3339Nano),
				}},
				"private_value": args["private_value"],
			},
		}, nil
	})

	for i := 0; i < 100; i++ {
		key := fmt.Sprintf("%064x", i+1)
		args := map[string]any{
			"actions":       []any{map[string]any{"type": "key", "keys": "left"}},
			"private_value": fmt.Sprintf("SECRET-%d", i),
		}
		frame := mutationFrame(key, args)
		// Simulate successful native dispatch whose WebSocket result was lost.
		_ = s.invokeWithReceipt(context.Background(), frame)
		fingerprint, err := mutationRequestFingerprint("desktop.use", args)
		if err != nil {
			t.Fatal(err)
		}
		lookup := frame
		lookup.Payload = map[string]any{"fingerprint": fingerprint}
		recovered := s.lookupMutationReceipt(context.Background(), lookup)
		raw, _ := json.Marshal(recovered)
		text := string(raw)
		for _, forbidden := range []string{"SECRET-IMAGE-BYTES", "SECRET-CLIPBOARD-OR-TYPED-TEXT", "SECRET-ARGUMENT", fmt.Sprintf("SECRET-%d", i)} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("receipt %d leaked %q: %s", i, forbidden, text)
			}
		}
		structured, _ := recovered["structuredContent"].(map[string]any)
		if recovered["isError"] == true || structured["receipt_found"] != true ||
			structured["receipt_recovered"] != true || structured["result_digest"] == "" {
			t.Fatalf("receipt %d not recovered: %#v", i, recovered)
		}
		// Even an accidental duplicate call with the exact key and fingerprint
		// must return the stored receipt rather than repeat the native effect.
		duplicate := s.invokeWithReceipt(context.Background(), frame)
		duplicateStructured, _ := duplicate["structuredContent"].(map[string]any)
		if duplicateStructured["receipt_recovered"] != true {
			t.Fatalf("duplicate %d did not return a receipt: %#v", i, duplicate)
		}
	}
	if calls.Load() != 100 {
		t.Fatalf("100 lost-response cases produced %d native effects, want 100", calls.Load())
	}
}

func TestSpec009MutationReceiptRejectsFingerprintConflict(t *testing.T) {
	s, calls := mutationReceiptFixture(t, func(context.Context, map[string]any) (any, error) {
		return map[string]any{"structuredContent": map[string]any{"status": "ready"}}, nil
	})
	key := strings.Repeat("b", 64)
	original := mutationFrame(key, map[string]any{"actions": []any{map[string]any{"type": "key", "keys": "left"}}})
	_ = s.invokeWithReceipt(context.Background(), original)
	conflicting := mutationFrame(key, map[string]any{"actions": []any{map[string]any{"type": "key", "keys": "right"}}})
	result := s.invokeWithReceipt(context.Background(), conflicting)
	if result["isError"] != true || receiptCode(result) != "IDEMPOTENCY_CONFLICT" || calls.Load() != 1 {
		t.Fatalf("conflicting replay was not refused before dispatch: calls=%d result=%#v", calls.Load(), result)
	}
	fingerprint, _ := mutationRequestFingerprint("desktop.use", conflicting.Payload["arguments"])
	conflicting.Payload = map[string]any{"fingerprint": fingerprint}
	lookup := s.lookupMutationReceipt(context.Background(), conflicting)
	if lookup["isError"] != true || receiptCode(lookup) != "IDEMPOTENCY_CONFLICT" || calls.Load() != 1 {
		t.Fatalf("conflicting lookup was not refused: calls=%d result=%#v", calls.Load(), lookup)
	}
}

func TestSpec009MutationFingerprintMatchesGatewayVector(t *testing.T) {
	fingerprint, err := mutationRequestFingerprint("desktop.use", map[string]any{
		"contract": float64(2),
		"actions":  []any{map[string]any{"type": "key", "keys": "left"}},
	})
	const vector = "8dba23eba24801c26126438378406b9fcd1df5501e2f15275a0305822605e652"
	if err != nil || fingerprint != vector {
		t.Fatalf("agent/gateway fingerprint mismatch: got=%s want=%s err=%v", fingerprint, vector, err)
	}
}
