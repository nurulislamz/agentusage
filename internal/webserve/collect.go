package webserve

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/daemon"
	"github.com/nurulislamz/agentusage/internal/providers"
	"github.com/nurulislamz/agentusage/internal/theme"
	"github.com/nurulislamz/agentusage/internal/version"
	"github.com/nurulislamz/agentusage/internal/view"
)

// directFetchTimeout caps one provider Fetch, matching the daemon poll loop.
const directFetchTimeout = 8 * time.Second

// collector gathers snapshots and turns them into the envelope, cached for one
// refresh interval.
type collector struct {
	source  string
	demo    bool
	version string
	now     func() time.Time
	collect func() (Envelope, error)
	catalog []CatalogEntry
	rt      *daemon.ViewRuntime
	cfg     atomic.Pointer[config.Config] // replaced by update, never modified

	fetchTimeout  time.Duration
	snapshotFetch func(ctx context.Context, refresh bool, accountID string) ([]core.UsageSnapshot, string, error)

	fetchMu  sync.Mutex // one fetch at a time
	mu       sync.Mutex // guards the cache and config updates
	cached   Envelope
	cachedAt time.Time
}

func newCollector(opts Options) *collector {
	cfg := config.DefaultConfig()
	if opts.Config != nil {
		cfg = *opts.Config
	}
	cfg.Theme = core.FirstNonEmpty(cfg.Theme, "Gruvbox")
	cfg.Dashboard.UsageMode = normalizeUsageMode(cfg.Dashboard.UsageMode)
	if cfg.UI.RefreshIntervalSeconds <= 0 {
		cfg.UI.RefreshIntervalSeconds = 30
	}
	if err := theme.LoadThemes(config.ConfigDir()); err != nil && core.DebugEnabled() {
		log.Printf("serve: theme load: %v", err)
	}
	theme.SetThemeByName(cfg.Theme)

	c := &collector{
		source:       cmp.Or(strings.ToLower(strings.TrimSpace(opts.Source)), "auto"),
		demo:         opts.Demo,
		version:      core.FirstNonEmpty(opts.Version, version.Version),
		now:          opts.Now,
		collect:      opts.Collect,
		rt:           daemon.NewViewRuntime(daemon.ResolveSocketPath(), core.DebugEnabled()),
		fetchTimeout: 12 * time.Second,
	}
	if c.now == nil {
		c.now = func() time.Time { return time.Now().UTC() }
	}
	for _, p := range providers.AllProviders() {
		c.catalog = append(c.catalog, CatalogEntry{ID: p.ID(), Name: view.ProviderName(p.ID())})
	}
	c.snapshotFetch = c.fetchSnapshots
	c.cfg.Store(&cfg)
	return c
}

func (c *collector) envelope() (Envelope, error) { return c.envelopeRefresh(false, "") }

// envelopeRefresh returns the cached envelope while it is fresh. refresh skips
// the cache and polls accountID, or every account when it is empty.
func (c *collector) envelopeRefresh(refresh bool, accountID string) (Envelope, error) {
	if c.collect != nil {
		env, err := c.collect()
		if err != nil {
			return Envelope{}, err
		}
		return c.decorate(env), nil
	}
	if env, ok := c.cachedEnvelope(refresh); ok {
		return env, nil
	}
	c.fetchMu.Lock()
	defer c.fetchMu.Unlock()
	if env, ok := c.cachedEnvelope(refresh); ok { // filled while waiting
		return env, nil
	}
	env, err := c.fetch(refresh, accountID)
	if err != nil {
		return Envelope{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cached, c.cachedAt = c.decorate(env), c.now()
	return c.cached, nil
}

func (c *collector) cachedEnvelope(refresh bool) (Envelope, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ttl := time.Duration(c.cfg.Load().UI.RefreshIntervalSeconds) * time.Second
	return c.cached, !refresh && !c.cachedAt.IsZero() && c.now().Sub(c.cachedAt) < ttl
}

// fetch runs snapshotFetch but gives up shortly after fetchTimeout, even if a
// provider ignores its context.
func (c *collector) fetch(refresh bool, accountID string) (Envelope, error) {
	ctx, cancel := context.WithTimeout(context.Background(), c.fetchTimeout)
	defer cancel()
	var env Envelope
	done := make(chan error, 1)
	go func() {
		snaps, source, err := c.snapshotFetch(ctx, refresh, accountID)
		env = Envelope{Source: source, Snapshots: snaps}
		done <- err
	}()
	select {
	case err := <-done:
		return env, err
	case <-time.After(c.fetchTimeout + 150*time.Millisecond):
		return Envelope{}, fmt.Errorf("serve: collecting snapshots: %w", context.DeadlineExceeded)
	}
}

// update changes the settings and re-renders the cached snapshots with them.
func (c *collector) update(change func(*config.Config)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cfg := *c.cfg.Load()
	change(&cfg)
	c.cfg.Store(&cfg)
	if !c.cachedAt.IsZero() {
		c.cached = c.decorate(Envelope{Source: c.cached.Source, Snapshots: c.cached.Snapshots})
	}
}

func normalizeUsageMode(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), config.UsageModeUsed) {
		return config.UsageModeUsed
	}
	return config.UsageModeRemaining
}

// decorate fills in everything derived from the snapshots and settings.
func (c *collector) decorate(env Envelope) Envelope {
	cfg := *c.cfg.Load()
	theme.SetThemeByName(cfg.Theme)
	opts := view.OptionsFromConfig(cfg)
	opts.Now = c.now()

	env.SchemaVersion = schemaVersion
	env.GeneratedAt = opts.Now
	env.AgentUsageVersion = c.version
	env.Source = cmp.Or(env.Source, c.source)
	env.Theme = cfg.Theme
	env.ThemeTokens = theme.ActiveTheme()
	env.AvailableThemes = theme.AvailableThemeNames()
	env.RefreshIntervalSeconds = cfg.UI.RefreshIntervalSeconds
	env.UsageMode = cfg.Dashboard.UsageMode
	env.Catalog = c.catalog
	env.Snapshots = stripRaw(env.Snapshots)
	env.Views = view.BuildAll(view.Visible(cfg, env.Snapshots), opts)
	env.ProviderCount = len(env.Views)
	env.OkCount, env.WarnCount, env.ErrCount = 0, 0, 0
	for _, v := range env.Views {
		switch v.Status {
		case core.StatusOK:
			env.OkCount++
		case core.StatusNearLimit:
			env.WarnCount++
		case core.StatusLimited, core.StatusError:
			env.ErrCount++
		}
	}
	if len(env.Snapshots) == 0 && !c.demo && env.Error == "" {
		env.Error = "No usage snapshots found. No active provider accounts or telemetry records detected."
	}
	return env
}

// fetchSnapshots reads the daemon (starting it if needed). When that has
// nothing usable, "auto" polls the providers in-process instead.
func (c *collector) fetchSnapshots(ctx context.Context, refresh bool, accountID string) ([]core.UsageSnapshot, string, error) {
	if c.demo {
		return demoSnapshots(c.now()), "demo", nil
	}
	if c.source != "direct" {
		read := c.rt.Read
		if refresh {
			read = func(ctx context.Context) daemon.SnapshotFrame { return c.rt.Refresh(ctx, accountID) }
		}
		if frame := read(ctx); daemon.SnapshotsHaveUsableData(frame.Snapshots) {
			return snapshotList(frame.Snapshots), "daemon", nil
		}
		// The runtime rejects a daemon of another version; read that one as is.
		socket := daemon.ResolveSocketPath()
		readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		snaps, err := daemon.NewClient(socket).ReadModel(readCtx)
		if err == nil {
			return snapshotList(snaps), "daemon", nil
		}
		err = fmt.Errorf("serve: collecting snapshots: reading daemon at %s: %w (start it with 'agentusage daemon install' or rerun with --source direct)", socket, err)
		if c.source == "daemon" {
			return nil, "", err
		}
		log.Printf("%v; polling providers directly", err)
	}
	snaps, err := collectDirect(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("serve: collecting snapshots: %w", err)
	}
	return snaps, "direct", nil
}

// collectDirect resolves accounts (manual, auto-detected and stored
// credentials) and fetches each one once, in parallel.
func collectDirect(ctx context.Context) ([]core.UsageSnapshot, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, fmt.Errorf("loading config: %w", err)
	}
	byID := make(map[string]core.UsageProvider)
	for _, p := range providers.AllProviders() {
		byID[p.ID()] = p
	}
	return fetchAll(ctx, daemon.ResolveAccounts(&cfg), byID), nil
}

// fetchAll runs one Fetch per account and returns when all finish or ctx is
// done; accounts still pending at cancellation get a timed-out error snapshot.
func fetchAll(ctx context.Context, accounts []core.AccountConfig, byID map[string]core.UsageProvider) []core.UsageSnapshot {
	errSnap := func(acct core.AccountConfig, msg string) core.UsageSnapshot {
		return core.UsageSnapshot{
			ProviderID: acct.Provider,
			AccountID:  acct.ID,
			Timestamp:  time.Now().UTC(),
			Status:     core.StatusError,
			Message:    msg,
		}
	}

	results := make(chan core.UsageSnapshot, len(accounts))
	var wg sync.WaitGroup
	for _, acct := range accounts {
		wg.Go(func() {
			provider, ok := byID[acct.Provider]
			if !ok {
				results <- errSnap(acct, fmt.Sprintf("no provider adapter registered for %q", acct.Provider))
				return
			}
			fetchCtx, cancel := context.WithTimeout(ctx, directFetchTimeout)
			defer cancel()
			snap, err := provider.Fetch(fetchCtx, acct)
			if err != nil {
				snap = errSnap(acct, err.Error())
			}
			daemon.CopyRawToAttributes(&snap)
			results <- snap
		})
	}
	go func() {
		wg.Wait()
		close(results)
	}()

	out := make([]core.UsageSnapshot, 0, len(accounts))
	got := make(map[string]bool, len(accounts))
	for {
		select {
		case <-ctx.Done():
			for _, acct := range accounts {
				if !got[acct.ID] {
					out = append(out, errSnap(acct, "fetch timed out"))
				}
			}
			return out
		case snap, ok := <-results:
			if !ok {
				return out
			}
			got[snap.AccountID] = true
			out = append(out, snap)
		}
	}
}

// snapshotList flattens a snapshot map in account-ID order; display order is
// applied later by view.Visible.
func snapshotList(m map[string]core.UsageSnapshot) []core.UsageSnapshot {
	out := make([]core.UsageSnapshot, 0, len(m))
	for _, id := range slices.Sorted(maps.Keys(m)) {
		out = append(out, m[id])
	}
	return out
}

// stripRaw returns copies of the snapshots without their Raw maps, where
// provider probes sometimes keep credential hints.
func stripRaw(snaps []core.UsageSnapshot) []core.UsageSnapshot {
	out := make([]core.UsageSnapshot, len(snaps))
	for i, snap := range snaps {
		out[i] = snap.DeepClone()
		out[i].Raw = nil
	}
	return out
}

// demoWindow is one made-up quota window.
type demoWindow struct {
	key     string
	used    float64 // percent
	window  string
	resetIn time.Duration
}

const day = 24 * time.Hour

func demoSnapshots(now time.Time) []core.UsageSnapshot {
	snaps := []core.UsageSnapshot{
		demoAccount(now, "cursor", "cursor-ide", "Pro",
			demoWindow{"plan_percent_used", 17.25, "month", 11*day + 17*time.Hour},
			demoWindow{"plan_auto_percent_used", 12, "month", 11*day + 17*time.Hour},
			demoWindow{"plan_api_percent_used", 48, "month", 11*day + 17*time.Hour}),
		demoAccount(now, "claude_code", "claude-code", "Max 5",
			demoWindow{"usage_five_hour", 38, "rolling-5h", 2*time.Hour + 15*time.Minute},
			demoWindow{"usage_seven_day", 54, "rolling-7d", 4*day + time.Hour}),
		demoAccount(now, "copilot", "copilot", "Individual",
			demoWindow{"premium_interactions_quota", 62, "month", 6 * day}),
		demoAccount(now, "gemini_cli", "gemini-cli", "Standard",
			demoWindow{"quota_pro", 85, "1d", 9 * time.Hour},
			demoWindow{"quota_flash", 20, "1d", 9 * time.Hour}),
		demoAccount(now, "opencode", "opencode-pro", "Pro",
			demoWindow{"rolling_usage", 15, "rolling-5h", 2*time.Hour + 30*time.Minute},
			demoWindow{"weekly_usage", 28, "7d", 3*day + 12*time.Hour},
			demoWindow{"monthly_usage_pct", 40, "month", 18*day + 6*time.Hour}),
		demoAccount(now, "command_code", "command-code", "GOAT",
			demoWindow{"five_hour_usage", 0, "5h", 4 * time.Hour},
			demoWindow{"weekly_usage", 20, "7d", 3 * day},
			demoWindow{"monthly_subscription", 51.2, "month", 15 * day}),
		demoAccount(now, "codex", "codex-cli", "Plus",
			demoWindow{"rate_limit_primary", 97, "5h", 48 * time.Minute},
			demoWindow{"rate_limit_secondary", 31, "7d", 5*day + 2*time.Hour}),
	}

	openrouter := demoAccount(now, "openrouter", "openrouter", "")
	used, limit, left := 15.80, 50.0, 34.20
	openrouter.Metrics["credit_balance"] = core.Metric{Used: &used, Limit: &limit, Remaining: &left, Unit: "USD", Window: "current"}

	expired := demoAccount(now, "codex", "codex-work", "Team")
	expired.Status = core.StatusAuth
	expired.Message = "Sign-in expired. Run codex login."
	return append(snaps, openrouter, expired)
}

func demoAccount(now time.Time, provider, account, plan string, windows ...demoWindow) core.UsageSnapshot {
	snap := core.NewUsageSnapshot(provider, account)
	snap.Timestamp = now
	snap.Status = core.StatusOK
	if plan != "" {
		snap.Attributes["plan_type"] = plan
	}
	for _, w := range windows {
		used, limit, left := w.used, 100.0, 100-w.used
		snap.Metrics[w.key] = core.Metric{Used: &used, Limit: &limit, Remaining: &left, Unit: "%", Window: w.window}
		snap.Resets[w.key] = now.Add(w.resetIn)
	}
	return snap
}
