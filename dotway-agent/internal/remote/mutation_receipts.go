package remote

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
)

const (
	mutationReceiptTTL        = 15 * time.Minute
	mutationReceiptMaxEntries = 2048
	mutationReceiptMaxPayload = 8 << 20
)

var (
	errMutationReceiptConflict = errors.New("mutation receipt fingerprint conflict")
	errMutationReceiptFull     = errors.New("mutation receipt cache is full")
	errMutationReceiptNotFound = errors.New("mutation receipt not found")
)

type mutationReceiptEntry struct {
	fingerprint string
	started     time.Time
	expires     time.Time
	done        chan struct{}
	receipt     map[string]any
	completed   bool
}

type mutationReceiptCache struct {
	mu      sync.Mutex
	entries map[string]*mutationReceiptEntry
	ttl     time.Duration
	max     int
}

func newMutationReceiptCache() *mutationReceiptCache {
	return &mutationReceiptCache{
		entries: make(map[string]*mutationReceiptEntry),
		ttl:     mutationReceiptTTL,
		max:     mutationReceiptMaxEntries,
	}
}

func (r *Runner) mutationReceiptStore() *mutationReceiptCache {
	r.receiptInit.Do(func() {
		r.receipts = newMutationReceiptCache()
	})
	return r.receipts
}

func mutationReceiptKey(actor, device, idempotencyKey string) string {
	digest := sha256.Sum256([]byte(strings.Join([]string{actor, device, idempotencyKey}, "\x00")))
	return hex.EncodeToString(digest[:])
}

func mutationRequestFingerprint(name string, args any) (string, error) {
	raw, err := json.Marshal(map[string]any{"name": name, "arguments": args})
	if err != nil {
		return "", err
	}
	if len(raw) > mutationReceiptMaxPayload {
		return "", errors.New("mutation request fingerprint payload too large")
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:]), nil
}

func validMutationFingerprint(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, ch := range value {
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
			return false
		}
	}
	return true
}

func receiptEligibleTool(name string) bool {
	switch name {
	case "write_file", "edit_block", "create_directory", "move_file", "write_pdf", "set_config_value",
		"desktop.click", "desktop.type", "desktop.use", "desktop.act", "desktop.write_clipboard",
		"browser.session", "browser.navigate", "browser.click", "browser.fill", "browser.tabs",
		"start_process", "interact_with_process", "force_terminate", "kill_process",
		"start_search", "stop_search", "privileged_process", "system.reboot", "system.shutdown",
		"agent.disconnect":
		return true
	default:
		return false
	}
}

func (c *mutationReceiptCache) cleanLocked(now time.Time) {
	for key, entry := range c.entries {
		if entry.completed && !entry.expires.IsZero() && !now.Before(entry.expires) {
			delete(c.entries, key)
			continue
		}
		// A crashed handler must not block a key forever. Removing stale
		// in-flight metadata does not replay anything; a later lookup returns
		// not found/outcome_unknown and callers must observe before acting.
		if !entry.completed && now.Sub(entry.started) > 30*time.Minute {
			delete(c.entries, key)
		}
	}
}

func (c *mutationReceiptCache) evictOldestCompletedLocked() bool {
	var oldestKey string
	var oldest time.Time
	for key, entry := range c.entries {
		if !entry.completed {
			continue
		}
		if oldestKey == "" || entry.expires.Before(oldest) {
			oldestKey, oldest = key, entry.expires
		}
	}
	if oldestKey == "" {
		return false
	}
	delete(c.entries, oldestKey)
	return true
}

func (c *mutationReceiptCache) begin(key, fingerprint string) (*mutationReceiptEntry, bool, error) {
	now := time.Now().UTC()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cleanLocked(now)
	if entry := c.entries[key]; entry != nil {
		if entry.fingerprint != fingerprint {
			return nil, false, errMutationReceiptConflict
		}
		return entry, false, nil
	}
	limit := c.max
	if limit <= 0 {
		limit = mutationReceiptMaxEntries
	}
	if len(c.entries) >= limit && !c.evictOldestCompletedLocked() {
		return nil, false, errMutationReceiptFull
	}
	entry := &mutationReceiptEntry{
		fingerprint: fingerprint,
		started:     now,
		done:        make(chan struct{}),
	}
	c.entries[key] = entry
	return entry, true, nil
}

func (c *mutationReceiptCache) complete(entry *mutationReceiptEntry, receipt map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry.completed {
		return
	}
	entry.receipt = cloneReceiptMap(receipt)
	entry.completed = true
	ttl := c.ttl
	if ttl <= 0 {
		ttl = mutationReceiptTTL
	}
	entry.expires = time.Now().UTC().Add(ttl)
	close(entry.done)
}

func (c *mutationReceiptCache) wait(ctx context.Context, entry *mutationReceiptEntry) (map[string]any, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-entry.done:
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !entry.completed || entry.receipt == nil {
		return nil, errMutationReceiptNotFound
	}
	return cloneReceiptMap(entry.receipt), nil
}

func (c *mutationReceiptCache) lookup(ctx context.Context, key, fingerprint string) (map[string]any, error) {
	now := time.Now().UTC()
	c.mu.Lock()
	c.cleanLocked(now)
	entry := c.entries[key]
	if entry == nil {
		c.mu.Unlock()
		return nil, errMutationReceiptNotFound
	}
	if entry.fingerprint != fingerprint {
		c.mu.Unlock()
		return nil, errMutationReceiptConflict
	}
	c.mu.Unlock()
	return c.wait(ctx, entry)
}

func cloneReceiptMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return map[string]any{
			"content":           []any{map[string]any{"type": "text", "text": "Mutation receipt could not be decoded."}},
			"isError":           true,
			"structuredContent": map[string]any{"code": "RECEIPT_INVALID", "retryable": false},
		}
	}
	var out map[string]any
	if json.Unmarshal(raw, &out) != nil {
		return nil
	}
	return out
}

var receiptTopFields = map[string]bool{
	"status": true, "code": true, "retryable": true, "completed": true, "verified": true,
	"state_epoch": true, "input_dispatched": true, "effect_dispatched": true,
	"contract": true, "scope_enforcement": true, "scope_mode": true,
}

var receiptActionFields = map[string]bool{
	"index": true, "type": true, "phase": true, "status": true, "code": true,
	"retryable": true, "input_dispatched": true, "effect_dispatched": true,
	"state_epoch": true, "duration_ms": true, "finished_at": true, "scope_id": true,
	"hash": true, "verified": true, "completed": true, "settle_deferred": true,
	"frame_unchanged_after_input": true,
}

func primitiveReceiptValue(value any) (any, bool) {
	switch value.(type) {
	case nil, bool, string, float64, float32, int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64:
		return value, true
	default:
		return nil, false
	}
}

func sanitizeActionReceipt(value any) map[string]any {
	raw, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	out := map[string]any{}
	for key, item := range raw {
		if receiptActionFields[key] {
			if clean, ok := primitiveReceiptValue(item); ok {
				out[key] = clean
			}
			continue
		}
		if key == "settle" {
			settle, _ := item.(map[string]any)
			safe := map[string]any{}
			for _, field := range []string{"settled", "changed", "settle_ms", "signal"} {
				if clean, ok := primitiveReceiptValue(settle[field]); ok {
					safe[field] = clean
				}
			}
			if len(safe) > 0 {
				out[key] = safe
			}
		}
	}
	return out
}

func sanitizedMutationReceipt(response map[string]any, fingerprint string) map[string]any {
	resultDigest := ""
	if raw, err := json.Marshal(response); err == nil {
		digest := sha256.Sum256(raw)
		resultDigest = "sha256:" + hex.EncodeToString(digest[:])
	}
	structured := map[string]any{
		"receipt_found":       true,
		"receipt_recovered":   true,
		"request_fingerprint": fingerprint,
		"result_digest":       resultDigest,
	}
	if source, ok := response["structuredContent"].(map[string]any); ok {
		for key, value := range source {
			if receiptTopFields[key] {
				if clean, ok := primitiveReceiptValue(value); ok {
					structured[key] = clean
				}
				continue
			}
			if key != "receipts" {
				continue
			}
			safeReceipts := []any{}
			switch values := value.(type) {
			case []any:
				for _, item := range values {
					if clean := sanitizeActionReceipt(item); len(clean) > 0 {
						safeReceipts = append(safeReceipts, clean)
					}
				}
			case []map[string]any:
				for _, item := range values {
					if clean := sanitizeActionReceipt(item); len(clean) > 0 {
						safeReceipts = append(safeReceipts, clean)
					}
				}
			}
			if len(safeReceipts) > 0 {
				structured["receipts"] = safeReceipts
			}
		}
	}
	out := map[string]any{
		"content": []any{map[string]any{
			"type": "text",
			"text": "Recovered mutation receipt. Observe current state before sending another input.",
		}},
		"structuredContent": structured,
	}
	if failed, _ := response["isError"].(bool); failed {
		out["isError"] = true
	}
	return out
}

func mutationReceiptError(code, message string) map[string]any {
	result := toolError(code, message)
	structured := result["structuredContent"].(map[string]any)
	structured["receipt_found"] = false
	structured["status"] = "outcome_unknown"
	return result
}

func (s *session) invokeWithReceipt(ctx context.Context, frame Frame) map[string]any {
	name, _ := frame.Payload["name"].(string)
	key := cleanMeta(frame.IdempotencyKey, 256)
	actor := cleanMeta(frame.Actor, 250)
	if key == "" || actor == "" || !receiptEligibleTool(name) {
		return s.invoke(ctx, frame)
	}
	args, _ := frame.Payload["arguments"].(map[string]any)
	fingerprint, err := mutationRequestFingerprint(name, args)
	if err != nil {
		return mutationReceiptError("RECEIPT_FINGERPRINT_INVALID", "Mutation request could not be fingerprinted safely.")
	}
	store := s.runner.mutationReceiptStore()
	cacheKey := mutationReceiptKey(actor, s.runner.identity.DeviceID, key)
	entry, leader, err := store.begin(cacheKey, fingerprint)
	switch {
	case errors.Is(err, errMutationReceiptConflict):
		return mutationReceiptError("IDEMPOTENCY_CONFLICT", "Idempotency key was already used for another mutation.")
	case err != nil:
		return mutationReceiptError("RECEIPT_CACHE_BUSY", "Mutation receipt cache is unavailable; no input was sent.")
	case !leader:
		receipt, waitErr := store.wait(ctx, entry)
		if waitErr != nil {
			return mutationReceiptError("RECEIPT_PENDING", "Original mutation receipt is not yet available; input was not repeated.")
		}
		return receipt
	default:
		response := s.invoke(ctx, frame)
		store.complete(entry, sanitizedMutationReceipt(response, fingerprint))
		return response
	}
}

func (s *session) lookupMutationReceipt(ctx context.Context, frame Frame) map[string]any {
	key := cleanMeta(frame.IdempotencyKey, 256)
	actor := cleanMeta(frame.Actor, 250)
	fingerprint, _ := frame.Payload["fingerprint"].(string)
	if key == "" || actor == "" || !validMutationFingerprint(fingerprint) {
		return mutationReceiptError("INVALID_RECEIPT_LOOKUP", "Receipt lookup binding is invalid.")
	}
	cacheKey := mutationReceiptKey(actor, s.runner.identity.DeviceID, key)
	receipt, err := s.runner.mutationReceiptStore().lookup(ctx, cacheKey, fingerprint)
	switch {
	case errors.Is(err, errMutationReceiptConflict):
		return mutationReceiptError("IDEMPOTENCY_CONFLICT", "Receipt fingerprint does not match the original mutation.")
	case err != nil:
		return mutationReceiptError("RECEIPT_NOT_FOUND", "Mutation receipt is unavailable; observe current state before another input.")
	default:
		return receipt
	}
}
