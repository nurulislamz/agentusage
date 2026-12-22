package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"strings"
	"sync"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

func (s *Service) runPollLoop(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.PollInterval)
	defer ticker.Stop()

	s.infof("poll_loop_start", "interval=%s", s.cfg.PollInterval)
	s.pollProviders(ctx)
	for {
		select {
		case <-ctx.Done():
			s.infof("poll_loop_stop", "reason=context_done")
			return
		case <-ticker.C:
			s.pollProviders(ctx)
		case <-s.pollKick:
			s.infof("poll_kick", "reason=on_demand")
			s.pollProviders(ctx)
		}
	}
}

func (s *Service) pollProviders(ctx context.Context) {
	s.pollProvidersTargeted(ctx, "", false, false)
}

func (s *Service) pollProvidersTargeted(ctx context.Context, targetAccountID string, manual bool, force bool) {
	if s == nil {
		return
	}
	if s.pollScheduler == nil {
		s.doPollTargeted(ctx, targetAccountID, manual, force)
		return
	}

	genID, isLeader, done := s.pollScheduler.BeginGeneration()
	if !isLeader {
		select {
		case <-done:
			return
		case <-ctx.Done():
			return
		}
	}
	defer s.pollScheduler.EndGeneration(genID)

	execCtx := ctx
	if s.ctx != nil {
		execCtx = s.ctx
	}
	s.doPollTargeted(execCtx, targetAccountID, manual, force)
}

func (s *Service) doPollTargeted(ctx context.Context, targetAccountID string, manual bool, force bool) {
	s.pollMu.Lock()
	defer s.pollMu.Unlock()
	started := time.Now()

	accounts, err := loadAccountsFunc()
	if err != nil {
		if s.shouldLog("poll_config_warning", 20*time.Second) {
			s.warnf("poll_config_warning", "error=%v", err)
		}
		return
	}
	if len(accounts) == 0 {
		if s.shouldLog("poll_no_accounts", 30*time.Second) {
			s.infof("poll_skipped", "reason=no_enabled_accounts")
		}
		return
	}

	if targetAccountID != "" {
		filtered := make([]core.AccountConfig, 0, 1)
		for _, acct := range accounts {
			if strings.EqualFold(acct.ID, targetAccountID) {
				filtered = append(filtered, acct)
				break
			}
		}
		if len(filtered) > 0 {
			accounts = filtered
		}
	}

	type providerResult struct {
		accountID string
		snapshot  core.UsageSnapshot
	}

	results := make(chan providerResult, len(accounts))
	var wg sync.WaitGroup

	for _, acct := range accounts {
		wg.Add(1)
		go func(account core.AccountConfig) {
			defer wg.Done()
			if snap := s.pollSingleAccount(ctx, account, manual, force); snap != nil {
				results <- providerResult{accountID: account.ID, snapshot: *snap}
			}
		}(acct)
	}

	go func() {
		wg.Wait()
		close(results)
	}()

	count := 0
	statusCounts := map[core.Status]int{}
	errorCount := 0
	for result := range results {
		count++
		statusCounts[result.snapshot.Status]++
		if result.snapshot.Status == core.StatusError {
			errorCount++
		}
	}
	if count == 0 {
		return
	}

	saveErr := s.persistSnapshots()
	if saveErr != nil && s.shouldLog("poll_save_warning", 10*time.Second) {
		s.warnf("poll_save_warning", "error=%v", saveErr)
	}

	durationMs := time.Since(started).Milliseconds()
	if saveErr != nil || errorCount > 0 || s.shouldLog("poll_cycle_info", 45*time.Second) {
		s.infof(
			"poll_cycle",
			"duration_ms=%d accounts=%d snapshots=%d status_ok=%d status_auth=%d status_limited=%d status_error=%d status_unknown=%d save_error=%t",
			durationMs,
			len(accounts),
			count,
			statusCounts[core.StatusOK],
			statusCounts[core.StatusAuth],
			statusCounts[core.StatusLimited],
			statusCounts[core.StatusError],
			statusCounts[core.StatusUnknown],
			saveErr != nil,
		)
	}
}

// maxUnchangedSkipAge bounds how long change detection may reuse a snapshot.
const maxUnchangedSkipAge = 5 * time.Minute

func (s *Service) skipUnchangedProvider(provider core.UsageProvider, acct core.AccountConfig) *core.UsageSnapshot {
	detector, ok := provider.(core.ChangeDetector)
	if !ok {
		return nil
	}

	s.pollStateMu.Lock()
	state := s.pollState[acct.ID]
	s.pollStateMu.Unlock()

	if state == nil || !state.hasSnap {
		return nil
	}

	now := s.now()
	if now.Sub(state.lastFetchAt) >= maxUnchangedSkipAge {
		return nil
	}
	if snapshotResetPassed(state.lastSnap, state.lastFetchAt, now) {
		core.Tracef("[poll] %s/%s: forcing refresh because a reset boundary passed after %s", acct.Provider, acct.ID, state.lastFetchAt.Format(time.RFC3339))
		return nil
	}

	changed, err := detector.HasChanged(acct, state.lastFetchAt)
	if err != nil || changed {
		return nil
	}

	core.Tracef("[poll] %s/%s: skipped (no change since %s)", acct.Provider, acct.ID, state.lastFetchAt.Format(time.RFC3339))
	snap := state.lastSnap
	return &snap
}

func (s *Service) pollSingleAccount(ctx context.Context, account core.AccountConfig, manual bool, force bool) *core.UsageSnapshot {
	select {
	case <-ctx.Done():
		return nil
	default:
	}

	provider, ok := s.providerByID[account.Provider]
	if !ok {
		snap := core.UsageSnapshot{
			ProviderID: account.Provider,
			AccountID:  account.ID,
			Timestamp:  s.now().UTC(),
			Status:     core.StatusError,
			Message:    fmt.Sprintf("no provider adapter registered for %q (restart/reinstall daemon if recently added)", account.Provider),
		}
		s.storePollState(account.ID, snap)
		return &snap
	}

	_, hasDetector := provider.(core.ChangeDetector)

	if manual {
		if !s.pollScheduler.ShouldPollManual(account.ID, force) {
			s.pollStateMu.Lock()
			state := s.pollState[account.ID]
			s.pollStateMu.Unlock()
			if state != nil && state.hasSnap {
				return &state.lastSnap
			}
		}
	} else {
		if !s.pollScheduler.ShouldPoll(account.ID, hasDetector) {
			s.pollStateMu.Lock()
			state := s.pollState[account.ID]
			s.pollStateMu.Unlock()
			if state != nil && state.hasSnap {
				return &state.lastSnap
			}
		}

		if cached := s.skipUnchangedProvider(provider, account); cached != nil {
			s.pollScheduler.RecordPoll(account.ID, false)
			return cached
		}
	}

	fetchStart := time.Now()
	fetchCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	snap, fetchErr := provider.Fetch(fetchCtx, account)
	if snap.Timestamp.IsZero() || snap.Timestamp.Before(fetchStart) {
		snap.Timestamp = s.now().UTC()
	}
	fetchDurationMs := time.Since(fetchStart).Milliseconds()
	if fetchErr != nil {
		s.warnf(
			"provider_fetch_error",
			"provider=%s account_id=%s duration_ms=%d error=%v",
			account.Provider, account.ID, fetchDurationMs, fetchErr,
		)
		s.pollStateMu.Lock()
		prevState := s.pollState[account.ID]
		s.pollStateMu.Unlock()
		if prevState != nil && prevState.hasSnap && (prevState.lastSnap.Status == core.StatusOK || prevState.lastSnap.Status == core.StatusLimited) {
			cached := prevState.lastSnap.DeepClone()
			cached.EnsureMaps()
			cached.Status = core.StatusError
			cached.Message = fetchErr.Error()
			cached.Diagnostics["last_error"] = fetchErr.Error()
			cached.Diagnostics["last_error_at"] = s.now().UTC().Format(time.RFC3339)
			snap = cached
		} else {
			snap = core.UsageSnapshot{
				ProviderID: account.Provider,
				AccountID:  account.ID,
				Timestamp:  s.now().UTC(),
				Status:     core.StatusError,
				Message:    fetchErr.Error(),
			}
		}
	} else {
		if s.shouldLog("provider_fetch_"+account.ID, 60*time.Second) {
			s.infof(
				"provider_fetch_success",
				"provider=%s account_id=%s duration_ms=%d status=%s",
				account.Provider, account.ID, fetchDurationMs, snap.Status,
			)
		}
		if snap.Status == core.StatusLimited {
			resetAt := findResetBoundary(snap)
			if !resetAt.IsZero() && resetAt.After(s.now()) {
				maxRateLimit := s.now().Add(2 * time.Hour)
				if resetAt.After(maxRateLimit) {
					resetAt = maxRateLimit
				}
				s.pollScheduler.RecordRateLimit(account.ID, resetAt)
			} else if resetAt.IsZero() {
				s.pollScheduler.RecordRateLimit(account.ID, s.now().Add(time.Minute))
			}
		} else if snap.Status == core.StatusOK {
			s.pollScheduler.ClearRateLimit(account.ID)
		} else if snap.Status == core.StatusError {
			s.pollStateMu.Lock()
			prevState := s.pollState[account.ID]
			s.pollStateMu.Unlock()
			if prevState != nil && prevState.hasSnap && (prevState.lastSnap.Status == core.StatusOK || prevState.lastSnap.Status == core.StatusLimited) {
				cached := prevState.lastSnap.DeepClone()
				cached.EnsureMaps()
				cached.Status = core.StatusError
				if snap.Message != "" {
					cached.Message = snap.Message
				}
				cached.Diagnostics["last_error"] = snap.Message
				cached.Diagnostics["last_error_at"] = s.now().UTC().Format(time.RFC3339)
				snap = cached
			}
		}
	}

	// Mirror non-diagnostic Raw metadata into Attributes so views still see
	// fields like plan_type after webserve strips Raw from API responses.
	copyRawToAttributes(&snap)

	changed := s.pollScheduler.SnapshotChanged(account.ID, snap)
	s.pollScheduler.RecordPoll(account.ID, changed)
	s.storePollState(account.ID, snap)
	return &snap
}

func copyRawToAttributes(snap *core.UsageSnapshot) {
	if snap == nil || len(snap.Raw) == 0 {
		return
	}
	snap.EnsureMaps()
	for k, v := range snap.Raw {
		if k == "" || v == "" {
			continue
		}
		lower := strings.ToLower(strings.TrimSpace(k))
		if strings.Contains(lower, "error") || strings.Contains(lower, "warning") || strings.HasSuffix(lower, "_err") || strings.HasSuffix(lower, "_warn") {
			if _, ok := snap.Diagnostics[k]; !ok {
				snap.Diagnostics[k] = v
			}
			continue
		}
		if _, ok := snap.Attributes[k]; !ok {
			snap.Attributes[k] = v
		}
	}
}

func (s *Service) storePollState(accountID string, snap core.UsageSnapshot) {
	s.pollStateMu.Lock()
	if s.pollState == nil {
		s.pollState = make(map[string]*providerPollState)
	}
	s.pollState[accountID] = &providerPollState{
		lastFetchAt: s.now(),
		lastSnap:    snap,
		hasSnap:     true,
	}
	s.pollStateMu.Unlock()
}

func isBillingOrQuotaResetKey(key string) bool {
	lower := strings.ToLower(key)
	for _, term := range []string{"billing", "cycle", "month", "plan", "credit", "quota"} {
		if strings.Contains(lower, term) {
			return true
		}
	}
	return false
}

func findResetBoundary(snap core.UsageSnapshot) time.Time {
	var earliest time.Time
	for key, resetAt := range snap.Resets {
		if resetAt.IsZero() {
			continue
		}
		if isBillingOrQuotaResetKey(key) {
			continue
		}
		if earliest.IsZero() || resetAt.Before(earliest) {
			earliest = resetAt
		}
	}
	return earliest
}

func snapshotResetPassed(snap core.UsageSnapshot, since, now time.Time) bool {
	if since.IsZero() || len(snap.Resets) == 0 {
		return false
	}
	for _, resetAt := range snap.Resets {
		if resetAt.IsZero() {
			continue
		}
		if resetAt.After(since) && !resetAt.After(now) {
			return true
		}
	}
	return false
}

type pollGeneration struct {
	id   uint64
	done chan struct{}
}

// PollScheduler manages per-provider adaptive backoff to reduce CPU usage when data
// sources are idle. Each account gets its own backoff state: when consecutive polls
// detect no changes, the effective interval increases until a provider-specific cap.
type PollScheduler struct {
	mu           sync.Mutex
	states       map[string]*pollBackoffState
	baseInterval time.Duration
	clock        core.Clock
	activeGen    *pollGeneration
	genCount     uint64
}

type pollBackoffState struct {
	lastPollAt          time.Time
	consecutiveNoChange int
	lastSnapshotHash    string
	hasLocalDetector    bool // true if provider implements ChangeDetector
	rateLimitUntil      time.Time
}

// backoff tier thresholds and multipliers
var backoffTiers = []struct {
	minNoChange int
	multiplier  int
}{
	{0, 1},   // 0-2:  1x (normal)
	{3, 2},   // 3-5:  2x
	{6, 6},   // 6-10: 6x
	{11, 8},  // 11-20: 8x
	{21, 16}, // 21+:  16x
}

const (
	// HTTP polls never run faster than this, even when refresh_interval_seconds is lower.
	minIntervalHTTP = 30 * time.Second
	// HTTP providers double their interval on each unchanged poll until this cap.
	maxIntervalHTTP = 8 * time.Minute
	// Local providers (with ChangeDetector) use tiered backoff up to 16x base.
	maxMultiplierLocal = 16
)

func newPollScheduler(baseInterval time.Duration) *PollScheduler {
	return &PollScheduler{
		states:       make(map[string]*pollBackoffState),
		baseInterval: baseInterval,
	}
}

func (ps *PollScheduler) now() time.Time {
	if ps != nil && ps.clock != nil {
		return ps.clock.Now()
	}
	return time.Now()
}

func (ps *PollScheduler) BeginGeneration() (genID uint64, isLeader bool, done <-chan struct{}) {
	ps.mu.Lock()
	defer ps.mu.Unlock()

	if ps.activeGen != nil {
		return ps.activeGen.id, false, ps.activeGen.done
	}
	ps.genCount++
	ch := make(chan struct{})
	ps.activeGen = &pollGeneration{id: ps.genCount, done: ch}
	return ps.genCount, true, ch
}

func (ps *PollScheduler) EndGeneration(genID uint64) {
	ps.mu.Lock()
	defer ps.mu.Unlock()

	if ps.activeGen != nil && ps.activeGen.id == genID {
		close(ps.activeGen.done)
		ps.activeGen = nil
	}
}

func (ps *PollScheduler) RecordRateLimit(accountID string, until time.Time) {
	ps.mu.Lock()
	defer ps.mu.Unlock()

	state, ok := ps.states[accountID]
	if !ok {
		state = &pollBackoffState{}
		ps.states[accountID] = state
	}
	state.rateLimitUntil = until
}

func (ps *PollScheduler) ClearRateLimit(accountID string) {
	ps.mu.Lock()
	defer ps.mu.Unlock()

	if state, ok := ps.states[accountID]; ok {
		state.rateLimitUntil = time.Time{}
	}
}

// ShouldPoll returns true if enough time has elapsed for this account's current
// backoff tier. If the provider implements ChangeDetector, mark it accordingly
// for the correct cap.
func (ps *PollScheduler) ShouldPoll(accountID string, hasLocalDetector bool) bool {
	ps.mu.Lock()
	defer ps.mu.Unlock()

	state, ok := ps.states[accountID]
	if !ok {
		ps.states[accountID] = &pollBackoffState{
			hasLocalDetector: hasLocalDetector,
		}
		return true // first poll always runs
	}
	state.hasLocalDetector = hasLocalDetector

	if !state.rateLimitUntil.IsZero() && ps.now().Before(state.rateLimitUntil) {
		return false
	}

	interval := ps.effectiveIntervalLocked(state)
	return ps.now().Sub(state.lastPollAt) >= interval
}

// ShouldPollManual returns true if the account is allowed to be polled during an
// explicit/manual poll. If force is true, all gates are bypassed. Otherwise,
// only active rate limits block the poll.
func (ps *PollScheduler) ShouldPollManual(accountID string, force bool) bool {
	if force {
		return true
	}
	if ps == nil {
		return true
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()

	state, ok := ps.states[accountID]
	if !ok {
		return true
	}
	if !state.rateLimitUntil.IsZero() && ps.now().Before(state.rateLimitUntil) {
		return false
	}
	return true
}

// RecordPoll records that a poll was executed. changed indicates whether the data
// actually differed from the previous poll.
func (ps *PollScheduler) RecordPoll(accountID string, changed bool) {
	ps.mu.Lock()
	defer ps.mu.Unlock()

	state, ok := ps.states[accountID]
	if !ok {
		state = &pollBackoffState{}
		ps.states[accountID] = state
	}

	state.lastPollAt = ps.now()
	if changed {
		state.consecutiveNoChange = 0
	} else {
		state.consecutiveNoChange++
	}
}

// SnapshotChanged compares a snapshot's metrics to the previous hash for this account.
// Returns true if the snapshot is different (or first time seen).
func (ps *PollScheduler) SnapshotChanged(accountID string, snap core.UsageSnapshot) bool {
	hash := hashSnapshotMetrics(snap)

	ps.mu.Lock()
	defer ps.mu.Unlock()

	state, ok := ps.states[accountID]
	if !ok {
		state = &pollBackoffState{}
		ps.states[accountID] = state
	}

	if state.lastSnapshotHash == "" || state.lastSnapshotHash != hash {
		state.lastSnapshotHash = hash
		return true
	}
	return false
}

func (ps *PollScheduler) effectiveIntervalLocked(state *pollBackoffState) time.Duration {
	if !state.hasLocalDetector {
		return httpPollInterval(ps.baseInterval, state.consecutiveNoChange)
	}

	multiplier := 1
	for _, tier := range backoffTiers {
		if state.consecutiveNoChange >= tier.minNoChange {
			multiplier = tier.multiplier
		}
	}
	if multiplier > maxMultiplierLocal {
		multiplier = maxMultiplierLocal
	}
	return ps.baseInterval * time.Duration(multiplier)
}

// httpPollInterval doubles the base interval for each consecutive unchanged poll,
// floored at minIntervalHTTP and capped at maxIntervalHTTP.
func httpPollInterval(base time.Duration, consecutiveNoChange int) time.Duration {
	if base < minIntervalHTTP {
		base = minIntervalHTTP
	}
	interval := base
	for i := 0; i < consecutiveNoChange; i++ {
		if interval >= maxIntervalHTTP {
			return maxIntervalHTTP
		}
		next := interval * 2
		if next > maxIntervalHTTP {
			return maxIntervalHTTP
		}
		interval = next
	}
	return interval
}

func hashSnapshotMetrics(snap core.UsageSnapshot) string {
	// Non-cryptographic hash for lightweight diff comparison (not security-sensitive).
	h := fnv.New128a()
	h.Write([]byte(string(snap.Status)))
	if data, err := json.Marshal(snap.Metrics); err == nil {
		h.Write(data)
	}
	return string(h.Sum(nil))
}
