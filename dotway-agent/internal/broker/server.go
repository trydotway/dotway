package broker

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	maxBody       = 256 * 1024
	clockSkew     = 30 * time.Second
	auditMaxBytes = 10 * 1024 * 1024
)

var privilegedCapabilities = map[string]bool{
	"process.run":     true,
	"system.reboot":   true,
	"system.shutdown": true,
}

func allowedCapability(value string) bool {
	return privilegedCapabilities[value]
}

type Server struct {
	Config  Config
	key     []byte
	profile *restrictionProfile
	mu      sync.Mutex
	replay  map[string]time.Time
	active  int
	http    *http.Server
}

func NewServer(c Config) (*Server, error) {
	var err error
	if c, err = normalize(c); err != nil {
		return nil, err
	}
	key, err := loadKey(c.KeyFile)
	if err != nil {
		return nil, err
	}
	profile, err := loadProfile(c.ProfileFile)
	if err != nil {
		return nil, err
	}
	return &Server{Config: c, key: key, profile: profile, replay: map[string]time.Time{}}, nil
}

func (s *Server) Serve() error {
	ln, err := listenEndpoint(s.Config)
	if err != nil {
		return err
	}
	defer removeEndpoint(s.Config)
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/run", s.handleRun)
	s.http = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	err = s.http.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (s *Server) Close(ctx context.Context) error {
	if s.http == nil {
		return nil
	}
	return s.http.Shutdown(ctx)
}

func (s *Server) handleRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/run" {
		writeBrokerJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
		return
	}
	s.mu.Lock()
	if s.active >= s.Config.MaxConcurrent {
		s.mu.Unlock()
		writeBrokerJSON(w, http.StatusTooManyRequests, map[string]any{"error": "privileged broker busy; retry later"})
		return
	}
	s.active++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.active--
		s.mu.Unlock()
	}()

	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil {
		writeBrokerJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request"})
		return
	}
	if len(body) > maxBody {
		writeBrokerJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "request too large"})
		return
	}
	ts := r.Header.Get("X-Dotway-Ts")
	if ts == "" {
		ts = r.Header.Get("X-Dotb-Ts")
	}
	nonceValue := r.Header.Get("X-Dotway-Nonce")
	if nonceValue == "" {
		nonceValue = r.Header.Get("X-Dotb-Nonce")
	}
	mac := r.Header.Get("X-Dotway-Mac")
	if mac == "" {
		mac = r.Header.Get("X-Dotb-Mac")
	}
	stamp, err := parseMillis(ts)
	if err != nil || time.Since(stamp) > clockSkew || time.Until(stamp) > clockSkew || !validNonce(nonceValue) {
		writeBrokerJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid local broker authentication"})
		return
	}
	s.mu.Lock()
	cutoff := time.Now().Add(-2 * clockSkew)
	for n, seen := range s.replay {
		if seen.Before(cutoff) {
			delete(s.replay, n)
		}
	}
	if _, exists := s.replay[nonceValue]; exists {
		s.mu.Unlock()
		writeBrokerJSON(w, http.StatusConflict, map[string]any{"error": "replayed local broker request"})
		return
	}
	expected := sign(s.key, ts, nonceValue, body)
	if !hmac.Equal([]byte(mac), []byte(expected)) {
		s.mu.Unlock()
		writeBrokerJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid local broker authentication"})
		return
	}
	s.replay[nonceValue] = time.Now()
	s.mu.Unlock()

	var req RunRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeBrokerJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON"})
		return
	}
	req.Context = normalizeContext(req.Context)
	if !allowedCapability(req.Capability) {
		s.audit(req, nil, 0, "denied", "capability_not_allowed")
		writeBrokerJSON(w, http.StatusForbidden, map[string]any{"error": "privileged capability is not allowed"})
		return
	}
	if err := s.profile.enforce(req); err != nil {
		s.audit(req, nil, 0, "denied", "organization_restriction")
		writeBrokerJSON(w, http.StatusForbidden, map[string]any{"error": err.Error()})
		return
	}
	started := time.Now()
	result, err := runCommand(r.Context(), req)
	if err != nil {
		s.audit(req, nil, time.Since(started), "failed", "execution_error")
		writeBrokerJSON(w, http.StatusInternalServerError, map[string]any{"error": truncate(err.Error(), 300)})
		return
	}
	result.Context = req.Context
	if s.profile != nil {
		id := s.profile.ID
		result.RestrictionProfile = &id
	}
	outcome := "completed"
	if result.ExitCode == nil || *result.ExitCode != 0 || result.TimedOut {
		outcome = "failed"
	}
	s.audit(req, &result, time.Since(started), outcome, "")
	writeBrokerJSON(w, http.StatusOK, map[string]any{"ok": true, "result": result})
}

func (s *Server) audit(req RunRequest, result *RunResult, duration time.Duration, outcome, reason string) {
	if s.Config.AuditFile == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(s.Config.AuditFile), 0o700)
	if info, err := os.Stat(s.Config.AuditFile); err == nil && info.Size() >= auditMaxBytes {
		_ = os.Remove(s.Config.AuditFile + ".1")
		_ = os.Rename(s.Config.AuditFile, s.Config.AuditFile+".1")
	}
	commandDigest := sha256.Sum256([]byte(req.Command))
	rec := map[string]any{
		"occurred_at": time.Now().UTC().Format(time.RFC3339Nano),
		"correlation_id": req.Context.CorrelationID, "job_id": req.Context.JobID,
		"actor": req.Context.Actor, "device_id": req.Context.DeviceID,
		"capability": req.Capability, "command_sha256": hex.EncodeToString(commandDigest[:]),
		"outcome": outcome, "duration_ms": duration.Milliseconds(), "reason": reason,
	}
	if result != nil {
		rec["exit_code"] = result.ExitCode
		rec["timed_out"] = result.TimedOut
		rec["truncated"] = result.Truncated
		rec["restriction_profile"] = result.RestrictionProfile
	}
	raw, _ := json.Marshal(rec)
	file, err := os.OpenFile(s.Config.AuditFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintln(file, string(raw))
	_ = file.Close()
	_ = os.Chmod(s.Config.AuditFile, 0o600)
}

func writeBrokerJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
