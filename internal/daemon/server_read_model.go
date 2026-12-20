package daemon

import (
	"github.com/nurulislamz/agentusage/internal/core"
)

func (s *Service) computeReadModel(req ReadModelRequest) map[string]core.UsageSnapshot {
	templates := ReadModelTemplatesFromRequest(req, disabledAccountsFromConfigFunc())
	if len(templates) == 0 {
		return map[string]core.UsageSnapshot{}
	}

	s.pollStateMu.Lock()
	defer s.pollStateMu.Unlock()

	for accountID := range templates {
		state := s.pollState[accountID]
		if state == nil || !state.hasSnap {
			continue
		}
		templates[accountID] = state.lastSnap.DeepClone()
	}
	return templates
}

func (s *Service) serviceContext(fallback interface{ Done() <-chan struct{} }) interface{ Done() <-chan struct{} } {
	_ = fallback
	return s.ctx
}
