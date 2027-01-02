package tools

import (
	"sync/atomic"
	"time"
)

// RunningCommands counts the commands and consoles that AI agents started here
// and that still run. They end with the Agent.
func RunningCommands() int {
	procSessions.RLock()
	defer procSessions.RUnlock()
	running := 0
	for _, s := range procSessions.m {
		s.mu.Lock()
		if !s.Finished {
			running++
		}
		s.mu.Unlock()
	}
	return running
}

var desktopWork struct {
	now  atomic.Int32
	last atomic.Int64 // Unix nanoseconds
}

func workOnDesktop() (done func()) {
	desktopWork.now.Add(1)
	return func() {
		desktopWork.last.Store(time.Now().UnixNano())
		desktopWork.now.Add(-1)
	}
}

// DesktopIdle tells how long no AI agent has used the screen. Dotway's own
// question must not cover a window that one is working in.
func DesktopIdle() time.Duration {
	if desktopWork.now.Load() > 0 {
		return 0
	}
	last := desktopWork.last.Load()
	if last == 0 {
		return 24 * time.Hour
	}
	return time.Since(time.Unix(0, last))
}
