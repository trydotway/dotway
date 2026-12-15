package main

import (
	"context"
	"sync"
	"time"
)

type snapshotMetadata struct {
	CoreVersion              string
	Attention                string
	FreshEnrollmentAttention string
	ComputerUseEnabled       bool
}

type snapshotMetadataCache struct {
	mu         sync.Mutex
	value      snapshotMetadata
	expires    time.Time
	loading    bool
	closed     bool
	generation uint64
	cancel     context.CancelFunc
	done       chan struct{}
}

// Infrequent metadata probes never block the connection switch.
func (c *snapshotMetadataCache) get(load func(context.Context) snapshotMetadata) snapshotMetadata {
	c.mu.Lock()
	defer c.mu.Unlock()
	value := c.value
	if value.CoreVersion == "" {
		value.CoreVersion = "Checking…"
	}
	if c.closed || c.loading || time.Now().Before(c.expires) {
		return value
	}
	c.loading = true
	done := make(chan struct{})
	c.done = done
	generation := c.generation
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	c.cancel = cancel
	go func() {
		value := load(ctx)
		cancel()
		c.mu.Lock()
		defer c.mu.Unlock()
		if !c.closed && generation == c.generation {
			c.value = value
			c.expires = time.Now().Add(15 * time.Second)
		}
		c.loading = false
		c.cancel = nil
		close(done)
	}()
	return value
}

func (c *snapshotMetadataCache) setComputerUse(enabled bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.value.ComputerUseEnabled = enabled
	c.generation++
	c.expires = time.Time{}
	if c.cancel != nil {
		c.cancel()
	}
}

func (c *snapshotMetadataCache) close(ctx context.Context) error {
	c.mu.Lock()
	c.closed = true
	if c.cancel != nil {
		c.cancel()
	}
	done := c.done
	c.mu.Unlock()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Settings and exports wait for metadata; connection polling stays fast.
func (c *snapshotMetadataCache) ready(ctx context.Context, load func(context.Context) snapshotMetadata) (snapshotMetadata, error) {
	c.get(load)
	c.mu.Lock()
	done := c.done
	c.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return snapshotMetadata{CoreVersion: "Unavailable"}, ctx.Err()
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	value := c.value
	if value.CoreVersion == "" {
		value.CoreVersion = "Unavailable"
	}
	return value, nil
}

func (s *UIService) loadSnapshotMetadata(ctx context.Context) snapshotMetadata {
	value := snapshotMetadata{CoreVersion: "Unavailable"}
	var workers sync.WaitGroup
	workers.Add(2)
	go func() {
		defer workers.Done()
		if diagnostics, err := s.controller.Diagnostics(ctx); err == nil {
			value.CoreVersion = diagnostics.ProductVersion()
			value.Attention = presentationAttention(diagnostics.Attention)
			value.FreshEnrollmentAttention = freshEnrollmentAttention(diagnostics.Attention)
		}
	}()
	go func() {
		defer workers.Done()
		if enabled, err := s.controller.ComputerUseStatus(ctx); err == nil {
			value.ComputerUseEnabled = enabled
		}
	}()
	workers.Wait()
	return value
}
