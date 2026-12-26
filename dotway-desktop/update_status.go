package main

import (
	"context"
	"dotway.dev/desktop/internal/safeurl"
	"errors"
	"sync"
	"time"
)

// Cache one discovery result per Desktop instance. No credentials, local data,
// arbitrary URLs or remote execution enter the update-discovery path.
type updateCache struct {
	check  sync.Mutex
	mu     sync.RWMutex
	status UpdateStatus
}

func (s *UIService) GetUpdateStatus(context.Context) UpdateStatus {
	channel := s.prefs.Get().UpdateChannel
	s.updates.mu.RLock()
	defer s.updates.mu.RUnlock()
	if s.updates.status.Channel != channel {
		status := UpdateStatus{CurrentVersion: s.version, Channel: channel}
		if microsoftStoreEdition {
			status.Error = storeManagedUpdateMessage
		} else {
			status.ReleaseURL = releasePageURL
		}
		return status
	}
	return s.updates.status
}

func (s *UIService) CheckForUpdates(ctx context.Context) UpdateStatus {
	s.updates.check.Lock()
	defer s.updates.check.Unlock()
	channel := s.prefs.Get().UpdateChannel
	status, err := fetchUpdate(ctx, s.version, channel)
	status.CheckedAt = time.Now().UTC().Format(time.RFC3339)
	if err != nil {
		status.Error = err.Error()
	}
	s.updates.mu.Lock()
	s.updates.status = status
	s.updates.mu.Unlock()
	if s.app != nil {
		s.app.Event.Emit("dotway:update-status")
	}
	return status
}

func (s *UIService) OpenOfficialReleases(ctx context.Context) error {
	if microsoftStoreEdition {
		return errors.New(storeManagedUpdateMessage)
	}
	// URL is constructed only from the fixed repository and a strict version.
	return safeurl.Open(s.GetUpdateStatus(ctx).ReleaseURL)
}

func (s *UIService) startUpdateChecks(ctx context.Context) {
	if microsoftStoreEdition {
		return
	}
	refresh := func() {
		if s.prefs.Get().CheckUpdatesAutomatically {
			s.CheckForUpdates(ctx)
		}
	}
	refresh()
	ticker := time.NewTicker(6 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			refresh()
		}
	}
}
