package daemon

import (
	"context"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

func (s *Service) enrichReadModelSnapshots(
	ctx context.Context,
	accounts []core.AccountConfig,
	modelNorm core.ModelNormalizationConfig,
	snaps map[string]core.UsageSnapshot,
) map[string]core.UsageSnapshot {
	if s == nil || len(snaps) == 0 {
		return snaps
	}
	out := make(map[string]core.UsageSnapshot, len(snaps))
	for id, snap := range snaps {
		out[id] = snap
	}
	out = s.overlayPollStateSnapshots(out)
	out = s.hydrateUnknownLocalSnapshots(ctx, accounts, modelNorm, out)
	return out
}

func (s *Service) overlayPollStateSnapshots(snaps map[string]core.UsageSnapshot) map[string]core.UsageSnapshot {
	s.pollStateMu.Lock()
	defer s.pollStateMu.Unlock()

	for accountID, snap := range snaps {
		state := s.pollState[accountID]
		if state == nil || !state.hasSnap {
			continue
		}
		polled := state.lastSnap
		if !snapshotMoreUsableThan(polled, snap) {
			continue
		}
		// Prefer the live poll, but keep telemetry-only metric keys from the
		// hydrated usage view. Same-second limit_snapshot dedup can leave
		// pollState newer than the DB row; wholesale replace would then drop
		// today_api_cost / window_cost / window_credit_spend until the next
		// real Fetch (ChangeDetector skips keep returning the newer poll).
		snaps[accountID] = mergePollOverlayOntoHydrated(polled, snap)
	}
	return snaps
}

// mergePollOverlayOntoHydrated returns a clone of polled with any metric keys
// that exist only on hydrated preserved. Poll metrics win on key conflicts so
// live quota gauges stay authoritative.
func mergePollOverlayOntoHydrated(polled, hydrated core.UsageSnapshot) core.UsageSnapshot {
	out := polled.DeepClone()
	out.EnsureMaps()
	for key, metric := range hydrated.Metrics {
		if _, exists := out.Metrics[key]; exists {
			continue
		}
		out.Metrics[key] = metric
	}
	return out
}

func snapshotMoreUsableThan(candidate, current core.UsageSnapshot) bool {
	if !snapshotHasUsableData(candidate) {
		return false
	}
	if !snapshotHasUsableData(current) {
		return true
	}
	if candidate.Timestamp.After(current.Timestamp) {
		return true
	}
	if current.Status == core.StatusUnknown && candidate.Status != core.StatusUnknown {
		return true
	}
	return false
}

func snapshotHasUsableData(snap core.UsageSnapshot) bool {
	if snap.Status != "" && snap.Status != core.StatusUnknown {
		return true
	}
	if len(snap.Metrics) > 0 || len(snap.Resets) > 0 {
		return true
	}
	return false
}

func (s *Service) hydrateUnknownLocalSnapshots(
	ctx context.Context,
	accounts []core.AccountConfig,
	modelNorm core.ModelNormalizationConfig,
	snaps map[string]core.UsageSnapshot,
) map[string]core.UsageSnapshot {
	for _, acct := range accounts {
		current, ok := snaps[acct.ID]
		if !ok || snapshotHasUsableData(current) {
			continue
		}
		provider, ok := s.providerByID[acct.Provider]
		if !ok {
			continue
		}
		if _, ok := provider.(core.ChangeDetector); !ok {
			continue
		}

		fetchCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		fresh, err := provider.Fetch(fetchCtx, acct)
		cancel()
		if err != nil {
			continue
		}
		fresh = core.NormalizeUsageSnapshotWithConfig(fresh, modelNorm)
		if snapshotHasUsableData(fresh) {
			snaps[acct.ID] = fresh
		}
	}
	return snaps
}
