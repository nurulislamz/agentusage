package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

const (
	providerFetchTimeout = 8 * time.Second
	// maxUnchangedSkipAge bounds how long change detection may reuse a snapshot.
	maxUnchangedSkipAge = 5 * time.Minute
	// HTTP providers are polled at least minIntervalHTTP apart, doubling on
	// each unchanged poll up to maxIntervalHTTP.
	minIntervalHTTP = 30 * time.Second
	maxIntervalHTTP = 8 * time.Minute
	// maxRateLimitWait caps how long a provider's reset time pauses polling.
	maxRateLimitWait = 2 * time.Hour
)

// accountState is what the daemon knows about one account.
type accountState struct {
	snap         *core.UsageSnapshot // latest snapshot, nil before the first
	fetchedAt    time.Time           // when snap was stored
	polledAt     time.Time           // last poll, including skipped fetches
	unchanged    int                 // polls in a row without a change
	metrics      string              // status and metrics of the last fetch
	limitedUntil time.Time
}

func (s *Service) runPollLoop(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.PollInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		s.poll(ctx, "", false, false)
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}

// poll fetches one account, or all when target is empty or unknown. manual
// skips the idle backoff; force also ignores rate limits. While a poll is
// running, further callers wait for it instead of starting another.
func (s *Service) poll(ctx context.Context, target string, manual, force bool) {
	s.mu.Lock()
	if running := s.polling; running != nil {
		s.mu.Unlock()
		select {
		case <-running:
		case <-ctx.Done():
		}
		return
	}
	done := make(chan struct{})
	s.polling = done
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.polling = nil
		s.mu.Unlock()
		close(done)
	}()

	started := time.Now()
	accounts, err := loadAccountsFunc()
	if err != nil {
		logf("poll_config_warning", "error=%v", err)
		return
	}
	if i := slices.IndexFunc(accounts, func(a core.AccountConfig) bool { return strings.EqualFold(a.ID, target) }); target != "" && i >= 0 {
		accounts = accounts[i : i+1]
	}
	var wg sync.WaitGroup
	for _, acct := range accounts {
		wg.Go(func() { s.pollAccount(ctx, acct, manual, force) })
	}
	wg.Wait()
	if len(accounts) > 0 {
		err = s.persistSnapshots()
	}
	logf("poll_cycle", "duration_ms=%d accounts=%d save_error=%v", time.Since(started).Milliseconds(), len(accounts), err)
}

func (s *Service) pollAccount(ctx context.Context, acct core.AccountConfig, manual, force bool) {
	if ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	state := s.accounts[acct.ID]
	s.mu.Unlock()
	now := s.now()

	provider, ok := s.providerByID[acct.Provider]
	if !ok {
		state.snap = errorSnapshot(acct, now, fmt.Sprintf("no provider adapter registered for %q (restart/reinstall daemon if recently added)", acct.Provider))
		state.fetchedAt = now
		s.setAccount(acct.ID, state)
		return
	}
	detector, _ := provider.(core.ChangeDetector)
	if state.snap != nil && !force {
		if now.Before(state.limitedUntil) || !manual && now.Sub(state.polledAt) < pollInterval(s.cfg.PollInterval, state.unchanged, detector != nil) {
			return
		}
		if !manual && unchangedSince(detector, acct, state, now) {
			state.polledAt = now
			state.unchanged++
			s.setAccount(acct.ID, state)
			return
		}
	}

	snap := s.fetch(ctx, provider, acct)
	switch snap.Status {
	case core.StatusOK:
		state.limitedUntil = time.Time{}
	case core.StatusLimited:
		if resetAt := findResetBoundary(snap); resetAt.IsZero() {
			state.limitedUntil = now.Add(time.Minute)
		} else if resetAt.After(now) {
			state.limitedUntil = now.Add(min(resetAt.Sub(now), maxRateLimitWait))
		}
	case core.StatusError:
		// Keep showing the last good numbers next to the error.
		if last := state.snap; last != nil && (last.Status == core.StatusOK || last.Status == core.StatusLimited) {
			kept := last.DeepClone()
			kept.EnsureMaps()
			kept.Status = core.StatusError
			kept.Message = core.FirstNonEmpty(snap.Message, kept.Message)
			kept.Diagnostics["last_error"] = snap.Message
			kept.Diagnostics["last_error_at"] = now.UTC().Format(time.RFC3339)
			snap = kept
		}
	}
	CopyRawToAttributes(&snap)

	metrics, _ := json.Marshal(snap.Metrics)
	if current := string(snap.Status) + string(metrics); current != state.metrics {
		state.metrics, state.unchanged = current, 0
	} else {
		state.unchanged++
	}
	state.snap, state.fetchedAt, state.polledAt = &snap, now, now
	s.setAccount(acct.ID, state)
}

// fetch calls the provider; a failure becomes an ERROR snapshot.
func (s *Service) fetch(ctx context.Context, provider core.UsageProvider, acct core.AccountConfig) core.UsageSnapshot {
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, providerFetchTimeout)
	defer cancel()
	snap, err := provider.Fetch(ctx, acct)
	if err != nil {
		snap = *errorSnapshot(acct, s.now(), err.Error())
	} else if snap.Timestamp.Before(started) {
		snap.Timestamp = s.now().UTC()
	}
	logf("provider_fetch", "provider=%s account_id=%s duration_ms=%d status=%s error=%v",
		acct.Provider, acct.ID, time.Since(started).Milliseconds(), snap.Status, err)
	return snap
}

func errorSnapshot(acct core.AccountConfig, at time.Time, message string) *core.UsageSnapshot {
	return &core.UsageSnapshot{ProviderID: acct.Provider, AccountID: acct.ID, Timestamp: at.UTC(), Status: core.StatusError, Message: message}
}

func (s *Service) setAccount(id string, state accountState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accounts[id] = state
}

// unchangedSince reports whether the provider's local files are untouched, so
// the stored snapshot can be reused for a while.
func unchangedSince(detector core.ChangeDetector, acct core.AccountConfig, state accountState, now time.Time) bool {
	if detector == nil || now.Sub(state.fetchedAt) >= maxUnchangedSkipAge || resetPassed(*state.snap, state.fetchedAt, now) {
		return false
	}
	changed, err := detector.HasChanged(acct, state.fetchedAt)
	return err == nil && !changed
}

// resetPassed reports whether a quota window ended since the last fetch.
func resetPassed(snap core.UsageSnapshot, since, now time.Time) bool {
	for _, resetAt := range snap.Resets {
		if resetAt.After(since) && !resetAt.After(now) {
			return true
		}
	}
	return false
}

// pollInterval is the wait before the next poll after a run of unchanged ones.
// Providers that watch local files (local) back off in steps of the base.
func pollInterval(base time.Duration, unchanged int, local bool) time.Duration {
	if !local {
		base = max(base, minIntervalHTTP)
		return max(base, min(base<<min(unchanged, 5), maxIntervalHTTP))
	}
	switch {
	case unchanged >= 21:
		return 16 * base
	case unchanged >= 11:
		return 8 * base
	case unchanged >= 6:
		return 6 * base
	case unchanged >= 3:
		return 2 * base
	}
	return base
}

// findResetBoundary is the earliest reset of a rate-limit window. Billing and
// plan resets are weeks away and don't say when a limit lifts.
func findResetBoundary(snap core.UsageSnapshot) (earliest time.Time) {
	for key, resetAt := range snap.Resets {
		billing := slices.ContainsFunc([]string{"billing", "cycle", "month", "plan", "credit", "quota"}, func(term string) bool {
			return strings.Contains(strings.ToLower(key), term)
		})
		if !billing && !resetAt.IsZero() && (earliest.IsZero() || resetAt.Before(earliest)) {
			earliest = resetAt
		}
	}
	return earliest
}

// CopyRawToAttributes mirrors provider metadata from Raw, which the web layer
// drops, into Attributes (or Diagnostics for errors and warnings).
func CopyRawToAttributes(snap *core.UsageSnapshot) {
	snap.EnsureMaps()
	for k, v := range snap.Raw {
		if k == "" || v == "" {
			continue
		}
		target := snap.Attributes
		lower := strings.ToLower(strings.TrimSpace(k))
		if strings.Contains(lower, "error") || strings.Contains(lower, "warning") || strings.HasSuffix(lower, "_err") || strings.HasSuffix(lower, "_warn") {
			target = snap.Diagnostics
		}
		if _, ok := target[k]; !ok {
			target[k] = v
		}
	}
}
