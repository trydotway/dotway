package updateflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"dotway.dev/agent/internal/cliruntime"
)

// A command that an AI runs belongs to the Agent and ends with it. So
// "dotway update --apply" installs nothing itself: it leaves a request for the
// running Agent, which starts the same installing process as for the Portal and
// the badge.

// Request asks the running Agent for an update.
type Request struct {
	ID                string    `json:"id"`
	Version           string    `json:"version"`
	Integrity         string    `json:"integrity"`
	PlatformIntegrity string    `json:"platform_integrity"`
	At                time.Time `json:"at"`
}

// requestAge: an Agent that starts later must not find an old wish.
const requestAge = 30 * time.Second

func requestPath(s cliruntime.Store) string { return filepath.Join(folder(s), "request") }

func WriteRequest(s cliruntime.Store, r Request) error {
	if !ValidID(r.ID) {
		return ErrInvalid
	}
	if err := os.MkdirAll(folder(s), 0o700); err != nil {
		return err
	}
	r.At = time.Now().UTC()
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(folder(s), ".request-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(raw)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), requestPath(s))
}

// TakeRequest returns a new request once.
func TakeRequest(s cliruntime.Store) (Request, bool) {
	raw, err := os.ReadFile(requestPath(s))
	if err != nil {
		return Request{}, false
	}
	if os.Remove(requestPath(s)) != nil {
		return Request{}, false
	}
	var r Request
	if len(raw) > 4096 || json.Unmarshal(raw, &r) != nil || !ValidID(r.ID) {
		return Request{}, false
	}
	age := time.Since(r.At)
	return r, age > -time.Second && age < requestAge
}

// Withdraw takes back a request that no Agent picked up.
func Withdraw(s cliruntime.Store) { _ = os.Remove(requestPath(s)) }

// Published returns the checksums of a version on npm: of the "dotway" package
// and of the one with the program for this computer.
func Published(ctx context.Context, version string) (integrity, platform string, err error) {
	read := func(name string) (string, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, registry+"/"+name+"/"+version, nil)
		if err != nil {
			return "", err
		}
		response, err := official().Do(request)
		if err != nil {
			return "", errors.New("the npm registry could not be reached")
		}
		defer response.Body.Close()
		var about struct {
			Version string
			Dist    struct{ Integrity string }
		}
		if response.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&about) != nil || about.Version != version {
			return "", fmt.Errorf("Dotway %s is not published for this computer", version)
		}
		return about.Dist.Integrity, nil
	}
	if integrity, err = read("dotway"); err == nil {
		platform, err = read("@trydotway%2f" + cliruntime.PackageName())
	}
	return integrity, platform, err
}
