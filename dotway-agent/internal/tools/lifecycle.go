package tools

import (
	"context"
	"sync"
)

// CloseRuntime releases core-owned terminal/SSH/search resources at service stop.
// The platform must stop accepting new tool calls before invoking it. A gateway
// reconnect alone must not call this: persistent user sessions must survive it.
func CloseRuntime(ctx context.Context) error {
	searches.RLock()
	activeSearches := make([]*searchSession, 0, len(searches.m))
	for _, s := range searches.m {
		activeSearches = append(activeSearches, s)
	}
	searches.RUnlock()
	for _, s := range activeSearches {
		s.Cancel()
	}
	procSessions.RLock()
	sessions := make([]*processSession, 0, len(procSessions.m))
	for _, s := range procSessions.m {
		sessions = append(sessions, s)
	}
	procSessions.RUnlock()
	var wg sync.WaitGroup
	for _, s := range sessions {
		wg.Add(1)
		go func(s *processSession) {
			defer wg.Done()
			_ = s.terminate()
			select {
			case <-s.Done:
			case <-ctx.Done():
			}
		}(s)
	}
	complete := make(chan struct{})
	go func() {
		wg.Wait()
		for _, s := range activeSearches {
			select {
			case <-s.Done:
			case <-ctx.Done():
				close(complete)
				return
			}
		}
		close(complete)
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-complete:
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	procSessions.Lock()
	procSessions.m = make(map[int]*processSession)
	procSessions.Unlock()
	searches.Lock()
	searches.m = make(map[string]*searchSession)
	searches.Unlock()
	return nil
}
