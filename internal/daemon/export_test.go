package daemon

import (
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

// Test-only hooks into daemon internals.

func (ps *PollScheduler) SetClock(clock core.Clock) {
	if ps == nil {
		return
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	ps.clock = clock
}

func (ps *PollScheduler) ActiveGenerationID() uint64 {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.activeGen != nil {
		return ps.activeGen.id
	}
	return 0
}

func (r *ViewRuntime) ResetEnsureThrottle() {
	if r == nil {
		return
	}
	r.ensureMu.Lock()
	r.lastEnsureAttempt = time.Time{}
	r.ensureMu.Unlock()
	r.SetClient(nil)
}

func (s *Service) WithClock(c core.Clock) *Service {
	if s != nil {
		s.clock = c
		if s.pollScheduler != nil {
			s.pollScheduler.SetClock(c)
		}
	}
	return s
}
