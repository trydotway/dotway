package remote

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestLegacyTextHashIdentityMigratesWithoutChangingEnrollment(t *testing.T) {
	source, target := t.TempDir(), t.TempDir()
	native, err := LoadOrCreateIdentity(source, true)
	if err != nil {
		t.Fatal(err)
	}
	legacyID := legacyDeviceID(native.PublicKey)
	if legacyID == native.DeviceID {
		t.Fatal("fixture must exercise distinct identity derivations")
	}
	pair := Pairing{Server: "https://gateway.example.test", DeviceID: legacyID, RequestID: "request-legacy"}
	if err = SavePairing(source, pair); err != nil {
		t.Fatal(err)
	}
	if _, err = MigrateLegacyStateForServer(target, source, pair.Server); err != nil {
		t.Fatal(err)
	}
	migrated, err := LoadOrCreateIdentity(target, false)
	if err != nil {
		t.Fatal(err)
	}
	if migrated.DeviceID != legacyID || migrated.PublicKey != native.PublicKey || migrated.PrivatePEM != native.PrivatePEM {
		t.Fatal("migration changed the enrolled device or key")
	}
	if err = ClearAuthorization(target, false); err != nil {
		t.Fatal(err)
	}
	recovered, err := LoadOrCreateIdentity(target, false)
	if err != nil || recovered.DeviceID != legacyID {
		t.Fatalf("binding lost after pairing removal: id=%s err=%v", recovered.DeviceID, err)
	}
	if err = ClearProfile(target); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"identity.pem", "identity-binding.json", "pairing.json"} {
		if _, err = os.Stat(filepath.Join(target, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("logout retained %s: %v", name, err)
		}
	}
}

func TestIdentityBindingRejectsForeignDeviceEvenWithMigrationRecord(t *testing.T) {
	state := t.TempDir()
	identity, err := LoadOrCreateIdentity(state, true)
	if err != nil {
		t.Fatal(err)
	}
	pair := Pairing{Server: "https://gateway.example.test", DeviceID: "pc111111111111111111", RequestID: "foreign"}
	if pair.DeviceID == identity.DeviceID {
		t.Fatal("unexpected fixture collision")
	}
	if err = SavePairing(state, pair); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(state, "migration.json"), []byte(`{"schema":1,"source":"/synthetic","files":["identity.pem","pairing.json"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = LoadOrCreateIdentity(state, false); !errors.Is(err, ErrIdentityMismatch) {
		t.Fatalf("foreign pairing accepted: %v", err)
	}
}

func TestIdentityBindingRejectsChangedKeyAndTamperedFingerprint(t *testing.T) {
	for _, mode := range []string{"key", "fingerprint"} {
		t.Run(mode, func(t *testing.T) {
			state := t.TempDir()
			identity, err := LoadOrCreateIdentity(state, true)
			if err != nil {
				t.Fatal(err)
			}
			if err = SavePairing(state, Pairing{Server: "https://gateway.example.test", DeviceID: identity.DeviceID, RequestID: "request"}); err != nil {
				t.Fatal(err)
			}
			if _, err = LoadOrCreateIdentity(state, false); err != nil {
				t.Fatal(err)
			}
			if mode == "key" {
				other, err := LoadOrCreateIdentity(t.TempDir(), true)
				if err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(filepath.Join(state, "identity.pem"), []byte(other.PrivatePEM), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				raw, err := os.ReadFile(filepath.Join(state, "identity-binding.json"))
				if err != nil {
					t.Fatal(err)
				}
				var binding identityBinding
				if err = json.Unmarshal(raw, &binding); err != nil {
					t.Fatal(err)
				}
				binding.Fingerprint = "unrelated-key"
				if err = atomicWriteJSON(filepath.Join(state, "identity-binding.json"), binding, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err = LoadOrCreateIdentity(state, false); !errors.Is(err, ErrIdentityMismatch) {
				t.Fatalf("tampering accepted: %v", err)
			}
		})
	}
}

func TestGatewayMismatchIsPermanentAndNeverMakesRequest(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(500) }))
	defer server.Close()
	state := t.TempDir()
	identity, err := LoadOrCreateIdentity(state, true)
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(Config{ServerURL: server.URL, StateDir: state}, identity)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = client.Status(t.Context(), Pairing{Server: "https://other.example.test", DeviceID: identity.DeviceID, RequestID: "request"})
	if !errors.Is(err, ErrIdentityMismatch) || !AuthenticationFailure(err) || calls.Load() != 0 {
		t.Fatalf("mismatch was not fail-closed: err=%v calls=%d", err, calls.Load())
	}
}

func TestStartupRetriesTransientGatewayFailureAndRecovers(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			w.WriteHeader(503)
			_, _ = w.Write([]byte(`{"error":"unavailable"}`))
			return
		}
		_, _ = w.Write([]byte(`{"request_id":"request","status":"approved"}`))
	}))
	defer server.Close()
	state := t.TempDir()
	identity, err := LoadOrCreateIdentity(state, true)
	if err != nil {
		t.Fatal(err)
	}
	if err = SavePairing(state, Pairing{Server: server.URL, DeviceID: identity.DeviceID, RequestID: "request"}); err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(Config{ServerURL: server.URL, StateDir: state, MaxBackoff: time.Second}, identity)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err = client.WaitUntilApproved(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("requests=%d, want 2", calls.Load())
	}
	lifecycle, err := ReadLifecycle(state)
	if err != nil || lifecycle.State != "reconnecting" {
		t.Fatalf("retry state=%s err=%v", lifecycle.State, err)
	}
}

func TestStartupCancellationInterruptsHTTPAndBackoff(t *testing.T) {
	for _, delay := range []bool{false, true} {
		t.Run(map[bool]string{false: "backoff", true: "http"}[delay], func(t *testing.T) {
			called := make(chan struct{}, 1)
			release := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called <- struct{}{}
				if delay {
					select {
					case <-r.Context().Done():
					case <-release:
					}
					return
				}
				w.WriteHeader(503)
			}))
			defer server.Close()
			defer close(release)
			state := t.TempDir()
			identity, err := LoadOrCreateIdentity(state, true)
			if err != nil {
				t.Fatal(err)
			}
			if err = SavePairing(state, Pairing{Server: server.URL, DeviceID: identity.DeviceID, RequestID: "request"}); err != nil {
				t.Fatal(err)
			}
			client, err := NewClient(Config{ServerURL: server.URL, StateDir: state}, identity)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- client.WaitUntilApproved(ctx) }()
			select {
			case <-called:
			case <-time.After(2 * time.Second):
				t.Fatal("no request")
			}
			cancel()
			select {
			case err = <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("got %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("cancel did not stop startup")
			}
		})
	}
}

func TestStartupAuthenticationFailureDoesNotRetry(t *testing.T) {
	for _, code := range []int{401, 403} {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"error":"authorization_required"}`))
		}))
		state := t.TempDir()
		identity, err := LoadOrCreateIdentity(state, true)
		if err != nil {
			t.Fatal(err)
		}
		if err = SavePairing(state, Pairing{Server: server.URL, DeviceID: identity.DeviceID, RequestID: "request"}); err != nil {
			t.Fatal(err)
		}
		client, err := NewClient(Config{ServerURL: server.URL, StateDir: state}, identity)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		err = client.WaitUntilApproved(ctx)
		cancel()
		server.Close()
		if !AuthenticationFailure(err) || calls.Load() != 1 {
			t.Fatalf("HTTP%d err=%v calls=%d", code, err, calls.Load())
		}
	}
}
