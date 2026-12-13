package remote

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCancelledEnrollmentResumesSameIdentityWithoutSecondBegin(t *testing.T) {
	state := t.TempDir()
	identity, err := LoadOrCreateIdentity(state, true)
	if err != nil {
		t.Fatal(err)
	}
	var begins atomic.Int32
	var approved atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/enrollment/begin":
			if begins.Add(1) > 1 {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":"device identity is pending"}`))
				return
			}
			var in map[string]string
			if json.NewDecoder(r.Body).Decode(&in) != nil || in["device_id"] != identity.DeviceID {
				t.Error("Begin changed the device identity")
				w.WriteHeader(400)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{
				"request_id": "pending-request", "code": "ABCD-EFGH",
				"expires": time.Now().Add(time.Minute).UTC().Format(time.RFC3339),
			})
		case "/api/v3/enrollment/status":
			status := "pending"
			if approved.Load() {
				status = "approved"
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"request_id": "pending-request", "status": status})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := NewClient(Config{StateDir: state, ServerURL: server.URL}, identity)
	if err != nil {
		t.Fatal(err)
	}
	first, err := client.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	_, err = client.WaitApproved(ctx, first.Pairing)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancel returned %v", err)
	}
	if err = WriteConnectionIntent(state, "stopped"); err != nil {
		t.Fatal(err)
	}
	if err = WriteLifecycle(state, "stopped", map[string]any{"reason": "explicit_stop"}); err != nil {
		t.Fatal(err)
	}
	reloaded, err := LoadOrCreateIdentity(state, false)
	if err != nil || reloaded.DeviceID != identity.DeviceID {
		t.Fatal("cancel changed identity")
	}
	client, err = NewClient(Config{StateDir: state, ServerURL: server.URL}, reloaded)
	if err != nil {
		t.Fatal(err)
	}
	pair, resumed, err := client.EnsureApproved(t.Context(), true)
	if err != nil || resumed == nil {
		t.Fatalf("pending resume failed: %v", err)
	}
	if pair.DeviceID != identity.DeviceID || resumed.VerificationURL != first.VerificationURL || resumed.Code == "" || begins.Load() != 1 {
		t.Fatal("resume changed identity, lost verification URL, or issued a duplicate Begin")
	}
	if _, pending, err := client.EnsureApproved(t.Context(), false); !errors.Is(err, ErrApprovalRequired) || pending != nil {
		t.Fatal("background pending exposed a code or began enrollment")
	}
	saved, err := LoadPairing(state)
	if err != nil || saved.ApprovalStatus != "pending" {
		t.Fatalf("pending status lost: %v", err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(state, pendingEnrollmentFile))
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("pending cache is not private")
		}
	}
	approved.Store(true)
	pair, pending, err := client.EnsureApproved(t.Context(), false)
	if err != nil || pending != nil || pair.ApprovalStatus != "approved" {
		t.Fatalf("approval failed: %v", err)
	}
	if _, err = os.Stat(filepath.Join(state, pendingEnrollmentFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("approved cache retained")
	}
	if err = WriteLifecycle(state, "stopped", nil); err != nil {
		t.Fatal(err)
	}
	if _, pending, err = client.EnsureApproved(t.Context(), true); err != nil || pending != nil || begins.Load() != 1 {
		t.Fatal("approved OFF/ON restarted enrollment")
	}
}

func pendingCacheFixture(t *testing.T) (*Client, Pairing) {
	t.Helper()
	state := t.TempDir()
	identity, err := LoadOrCreateIdentity(state, true)
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(Config{StateDir: state, ServerURL: "https://gateway.example.test"}, identity)
	if err != nil {
		t.Fatal(err)
	}
	pair := Pairing{Server: client.config.ServerURL, DeviceID: identity.DeviceID, RequestID: "pending-request", ApprovalStatus: "pending"}
	if err = SavePairing(state, pair); err != nil {
		t.Fatal(err)
	}
	if err = client.cachePendingEnrollment(pair, "abc123def456"); err != nil {
		t.Fatal(err)
	}
	return client, pair
}

func TestPendingCacheMissingTamperedOrExpiredFailsClosed(t *testing.T) {
	for _, kind := range []string{"missing", "invalid_json", "server", "device", "request", "schema", "code", "expired", "overlong_ttl", "future_issue", "permissions"} {
		t.Run(kind, func(t *testing.T) {
			if kind == "permissions" && runtime.GOOS == "windows" {
				t.Skip("POSIX permissions")
			}
			client, pair := pendingCacheFixture(t)
			path := filepath.Join(client.config.StateDir, pendingEnrollmentFile)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var value pendingEnrollmentCache
			if err = json.Unmarshal(raw, &value); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "missing":
				err = os.Remove(path)
			case "invalid_json":
				err = os.WriteFile(path, []byte("{"), 0600)
			case "permissions":
				err = os.Chmod(path, 0644)
			default:
				switch kind {
				case "server":
					value.Server = "https://foreign.example.test"
				case "device":
					value.DeviceID = "pc222222222222222222"
				case "request":
					value.RequestID = "another-request"
				case "schema":
					value.Schema = 99
				case "code":
					value.Code = "INVALID!CODE"
				case "expired":
					value.ExpiresAt = time.Now().Add(-time.Second)
				case "overlong_ttl":
					value.ExpiresAt = value.IssuedAt.Add(11 * time.Minute)
				case "future_issue":
					value.IssuedAt = time.Now().Add(time.Minute)
				}
				err = atomicWriteJSON(path, value, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			result, err := client.resumePendingEnrollment(pair)
			if !errors.Is(err, ErrPendingVerificationUnavailable) || result.Code != "" || result.VerificationURL != "" {
				t.Fatal("invalid pending cache was used")
			}
			if _, err = os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("invalid cache retained")
			}
		})
	}
}

func TestPendingCacheClearsOnNonPendingStateAndLogout(t *testing.T) {
	for _, status := range []string{"", "verified", "approved", "rejected", "revoked", "expired", "logout"} {
		t.Run(status, func(t *testing.T) {
			client, pair := pendingCacheFixture(t)
			var err error
			if status == "logout" {
				err = ClearProfile(client.config.StateDir)
			} else {
				pair.ApprovalStatus = status
				err = SavePairing(client.config.StateDir, pair)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = os.Stat(filepath.Join(client.config.StateDir, pendingEnrollmentFile)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("non-pending cache retained")
			}
		})
	}
}

func TestPendingCacheExpiryIsBoundedAndPairingContainsNoCode(t *testing.T) {
	client, pair := pendingCacheFixture(t)
	pair.Expires = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	if err := client.cachePendingEnrollment(pair, "abc123def456"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(client.config.StateDir, pendingEnrollmentFile))
	if err != nil {
		t.Fatal(err)
	}
	var value pendingEnrollmentCache
	if err = json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	if value.ExpiresAt.Sub(value.IssuedAt) > 10*time.Minute {
		t.Fatal("cache TTL exceeds ten minutes")
	}
	raw, err = os.ReadFile(filepath.Join(client.config.StateDir, "pairing.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(raw)), "abc123def456") {
		t.Fatal("pairing contains verification code")
	}
}

func TestPendingResumeRejectsCacheExpiryBeyondGatewayExpiry(t *testing.T) {
	for _, kind := range []string{"extended_cache", "invalid_gateway_expiry", "expired_gateway"} {
		t.Run(kind, func(t *testing.T) {
			client, pair := pendingCacheFixture(t)
			pair.Expires = time.Now().Add(time.Minute).UTC().Format(time.RFC3339)
			if err := client.cachePendingEnrollment(pair, "abc123def456"); err != nil {
				t.Fatal(err)
			}
			if _, err := client.resumePendingEnrollment(pair); err != nil {
				t.Fatalf("valid bounded cache rejected: %v", err)
			}
			path := filepath.Join(client.config.StateDir, pendingEnrollmentFile)
			switch kind {
			case "extended_cache":
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var value pendingEnrollmentCache
				if err = json.Unmarshal(raw, &value); err != nil {
					t.Fatal(err)
				}
				// Still within the local ten-minute bound, but longer than
				// the Gateway lifetime attached to this pending request.
				value.ExpiresAt = value.IssuedAt.Add(2 * time.Minute)
				if err = atomicWriteJSON(path, value, 0600); err != nil {
					t.Fatal(err)
				}
			case "invalid_gateway_expiry":
				pair.Expires = "invalid"
			case "expired_gateway":
				pair.Expires = time.Now().Add(-time.Second).UTC().Format(time.RFC3339)
			}
			result, err := client.resumePendingEnrollment(pair)
			if !errors.Is(err, ErrPendingVerificationUnavailable) || result.Code != "" || result.VerificationURL != "" {
				t.Fatal("cache outlived the authoritative Gateway expiry")
			}
			if _, err = os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("invalid cache retained")
			}
		})
	}
}
