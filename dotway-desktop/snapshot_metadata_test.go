package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func metadataEventually(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("metadata cache did not settle")
}

func TestSlowMetadataDoesNotBlockConnectionSnapshots(t *testing.T) {
	var cache snapshotMetadataCache
	defer cache.close(context.Background())
	var calls atomic.Int32
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	load := func(ctx context.Context) snapshotMetadata {
		calls.Add(1)
		entered <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return snapshotMetadata{CoreVersion: "fixture-v1", Attention: "fixture warning"}
	}
	returned := make(chan snapshotMetadata, 1)
	go func() { returned <- cache.get(load) }()
	select {
	case value := <-returned:
		if value.CoreVersion != "Checking…" {
			t.Fatalf("initial metadata=%+v", value)
		}
	case <-time.After(time.Second):
		t.Fatal("metadata held up the connection snapshot")
	}
	<-entered
	for i := 0; i < 20; i++ {
		cache.get(load)
	}
	if calls.Load() != 1 {
		t.Fatalf("duplicate metadata workers: %d", calls.Load())
	}
	close(release)
	metadataEventually(t, func() bool { return cache.get(load).CoreVersion == "fixture-v1" })
	value := cache.get(load)
	if value.Attention != "fixture warning" || calls.Load() != 1 {
		t.Fatalf("cache not reused: %+v calls=%d", value, calls.Load())
	}
}

func TestMetadataInvalidationRejectsOldPermissionResult(t *testing.T) {
	var cache snapshotMetadataCache
	defer cache.close(context.Background())
	entered := make(chan struct{})
	canceled := make(chan struct{})
	cache.get(func(ctx context.Context) snapshotMetadata {
		close(entered)
		<-ctx.Done()
		close(canceled)
		return snapshotMetadata{CoreVersion: "old", ComputerUseEnabled: true}
	})
	<-entered
	cache.setComputerUse(false)
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("invalidation did not cancel old probe")
	}
	fresh := func(context.Context) snapshotMetadata {
		return snapshotMetadata{CoreVersion: "new", ComputerUseEnabled: false}
	}
	metadataEventually(t, func() bool { return cache.get(fresh).CoreVersion == "new" })
	if cache.get(fresh).ComputerUseEnabled {
		t.Fatal("old permission probe overwrote new settings")
	}
}

func TestShutdownCancelsMetadataAndPreventsRestart(t *testing.T) {
	var cache snapshotMetadataCache
	entered := make(chan struct{})
	canceled := make(chan struct{})
	cache.get(func(ctx context.Context) snapshotMetadata {
		close(entered)
		<-ctx.Done()
		close(canceled)
		return snapshotMetadata{CoreVersion: "late"}
	})
	<-entered
	cache.close(context.Background())
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("shutdown left metadata subprocess work alive")
	}
	value := cache.get(func(context.Context) snapshotMetadata {
		t.Error("closed cache restarted a worker")
		return snapshotMetadata{}
	})
	if value.CoreVersion == "late" {
		t.Fatal("shutdown accepted a late metadata result")
	}
}

func TestAppliedPermissionIsVisibleBeforeBackgroundRefresh(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "disable", true: "enable"}[enabled], func(t *testing.T) {
			var cache snapshotMetadataCache
			defer cache.close(context.Background())
			original := func(context.Context) snapshotMetadata {
				return snapshotMetadata{CoreVersion: "warm", ComputerUseEnabled: !enabled}
			}
			metadataEventually(t, func() bool { return cache.get(original).CoreVersion == "warm" })
			cache.setComputerUse(enabled)
			slow := func(ctx context.Context) snapshotMetadata {
				<-ctx.Done()
				return snapshotMetadata{CoreVersion: "late", ComputerUseEnabled: !enabled}
			}
			if got := cache.get(slow); got.ComputerUseEnabled != enabled {
				t.Fatalf("successful setting reverted while metadata refresh was pending: %+v", got)
			}
		})
	}
}

func TestMetadataShutdownWaitsForWorkerCleanup(t *testing.T) {
	var cache snapshotMetadataCache
	entered := make(chan struct{})
	canceled := make(chan struct{})
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	cache.get(func(ctx context.Context) snapshotMetadata {
		close(entered)
		<-ctx.Done()
		close(canceled)
		<-release
		return snapshotMetadata{CoreVersion: "late"}
	})
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- cache.close(ctx) }()
	<-canceled
	select {
	case <-finished:
		t.Fatal("shutdown returned before worker cleanup completed")
	default:
	}
	close(release)
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("shutdown did not reap completed worker")
	}
}

func TestDetailedMetadataWaitsForColdProbe(t *testing.T) {
	var cache snapshotMetadataCache
	defer cache.close(context.Background())
	entered := make(chan struct{})
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	loader := func(ctx context.Context) snapshotMetadata {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return snapshotMetadata{CoreVersion: "verified-version", Attention: "verified diagnostic"}
	}
	cache.get(loader)
	<-entered
	result := make(chan snapshotMetadata, 1)
	go func() { value, _ := cache.ready(context.Background(), loader); result <- value }()
	select {
	case <-result:
		t.Fatal("explicit diagnostics returned a cold placeholder")
	default:
	}
	close(release)
	select {
	case value := <-result:
		if value.CoreVersion != "verified-version" || value.Attention != "verified diagnostic" {
			t.Fatalf("lost diagnostic metadata: %+v", value)
		}
	case <-time.After(time.Second):
		t.Fatal("explicit metadata request did not finish")
	}
}
