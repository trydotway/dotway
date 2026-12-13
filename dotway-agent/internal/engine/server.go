package engine

import (
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

type Server struct {
	Registry *Registry
	Logger   *log.Logger
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", s.health)
	mux.HandleFunc("/tools", s.tools)
	mux.HandleFunc("/call", s.call)
	return mux
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "product": "dotway"})
}

func (s *Server) tools(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tools": s.Registry.Tools()})
}

func (s *Server) call(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var frame struct {
		Name           string         `json:"name"`
		Arguments      map[string]any `json:"arguments"`
		CorrelationID  string         `json:"correlation_id,omitempty"`
		JobID          string         `json:"job_id,omitempty"`
		Actor          string         `json:"actor,omitempty"`
		BoundDevice    string         `json:"bound_device,omitempty"`
		IdempotencyKey string         `json:"idempotency_key,omitempty"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20))
	if err := dec.Decode(&frame); err != nil || frame.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request"})
		return
	}
	if (strings.HasPrefix(frame.Name, "screen.") || strings.HasPrefix(frame.Name, "desktop.")) &&
		!localDesktopCall(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "desktop calls on the local server require a loopback client"})
		return
	}
	ctx := WithExecutionMeta(r.Context(), ExecutionMeta{
		CorrelationID: frame.CorrelationID, JobID: frame.JobID, Actor: frame.Actor,
		DeviceID: frame.BoundDevice, IdempotencyKey: frame.IdempotencyKey,
	})
	result, err := s.Registry.Call(ctx, frame.Name, frame.Arguments)
	if err != nil {
		if s.Logger != nil && !errors.Is(err, r.Context().Err()) {
			s.Logger.Printf("tool=%s failed", frame.Name)
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// The standalone HTTP surface is for local clients. Remote desktop requests
// use the authenticated gateway transport, not an exposed standalone port.
func localDesktopCall(r *http.Request) bool {
	if r.Header.Get("Origin") != "" {
		return false
	}
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !isLoopback(peer) {
		return false
	}
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = strings.Trim(r.Host, "[]")
	}
	return strings.EqualFold(host, "localhost") || isLoopback(host)
}

func isLoopback(host string) bool {
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
