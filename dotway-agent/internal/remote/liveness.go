package remote

import (
	"context"
	"errors"
	"time"
)

// A connection can die without a word: the computer slept, the network changed
// or a router forgot it. Writes still succeed into the send buffer, and Linux
// waits about 15 minutes before it gives up. Until then the Agent looks online
// and answers nobody. So it asks the Gateway for a sign of life.

const (
	livenessEvery    = 20 * time.Second
	livenessPatience = 12 * time.Second // for one answer
	livenessMisses   = 2                // in a row
)

var errGatewaySilent = errors.New("Dotway Gateway stopped answering")

// watchGateway returns errGatewaySilent when the Gateway stopped answering. It
// never judges a way that has not passed on an answer before, and it does not
// ask while results are on their way: on a slow line they come first, and a
// question stuck behind them would end a healthy session.
func (s *session) watchGateway(ctx context.Context, every, patience time.Duration) error {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	proven, misses := false, 0
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		if s.busy(every) {
			misses = 0
			continue
		}
		pingCtx, cancel := context.WithTimeout(ctx, patience)
		err := s.conn.Ping(pingCtx)
		cancel()
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err == nil:
			proven, misses = true, 0
		case proven && !s.busy(every):
			if misses++; misses >= livenessMisses {
				return errGatewaySilent
			}
		}
	}
}

// busy reports whether a request runs or a result was sent within the last while.
func (s *session) busy(while time.Duration) bool {
	s.active.Lock()
	running := len(s.jobs) > 0
	s.active.Unlock()
	return running || time.Since(time.Unix(0, s.lastResult.Load())) < while
}
