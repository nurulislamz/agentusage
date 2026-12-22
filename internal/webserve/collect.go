package webserve

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/daemon"
	"github.com/nurulislamz/agentusage/internal/providers"
	"github.com/nurulislamz/agentusage/internal/theme"
	"github.com/nurulislamz/agentusage/internal/version"
	"github.com/nurulislamz/agentusage/internal/view"
)

type collector struct {
	mu       sync.Mutex
	fetchMu  sync.Mutex
	cached   Envelope
	cachedAt time.Time
	ttl      time.Duration
	source   string
	demo     bool
	meta     collectorMeta
	opts     Options
	now      func() time.Time
	collect  CollectFunc
	rt       *daemon.ViewRuntime

	fetchTimeout  time.Duration
	snapshotFetch func(ctx context.Context, refresh bool, accountID string) ([]core.UsageSnapshot, string, error)
}

type collectorMeta struct {
	version        string
	theme          string
	refreshSeconds int
	catalog        []CatalogEntry
}

func newCollector(opts Options) *collector {
	refresh := opts.RefreshSeconds
	if refresh <= 0 {
		refresh = 30
	}
	src := strings.ToLower(strings.TrimSpace(opts.Source))
	if src == "" {
		src = "auto"
	}
	now := opts.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	cfg := configOrDefault(opts)
	if err := theme.LoadThemes(config.ConfigDir()); err != nil && core.DebugEnabled() {
		log.Printf("serve: theme load: %v", err)
	}
	if name := strings.TrimSpace(core.FirstNonEmpty(opts.Theme, cfg.Theme)); name != "" {
		theme.SetThemeByName(name)
	}
	rt := daemon.NewViewRuntime(nil, daemon.ResolveSocketPath(), core.DebugEnabled())

	c := &collector{
		ttl:    time.Duration(refresh) * time.Second,
		source: src,
		demo:   opts.Demo,
		now:    now,
		opts:   opts,
		rt:     rt,
		meta: collectorMeta{
			version:        strings.TrimSpace(opts.Version),
			theme:          strings.TrimSpace(opts.Theme),
			refreshSeconds: refresh,
			catalog:        providerCatalog(),
		},
		collect:      opts.Collect,
		fetchTimeout: 12 * time.Second,
	}
	if c.meta.version == "" {
		c.meta.version = strings.TrimSpace(version.Version)
	}
	if c.meta.theme == "" {
		c.meta.theme = "Gruvbox"
	}
	return c
}

func (c *collector) envelope() (Envelope, error) {
	return c.envelopeRefresh(false, "")
}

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

	if env, ok := c.cachedEnvelope(refresh); ok {
		return env, nil
	}

	env, err := c.fetch(refresh, accountID)
	if err != nil {
		return Envelope{}, err
	}
	env = c.decorate(env)
	c.mu.Lock()
	c.cached = env
	c.cachedAt = c.now()
	c.mu.Unlock()
	return env, nil
}

func (c *collector) cachedEnvelope(refresh bool) (Envelope, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if refresh || c.cachedAt.IsZero() || c.ttl <= 0 {
		return Envelope{}, false
	}
	if c.now().Sub(c.cachedAt) >= c.ttl {
		return Envelope{}, false
	}
	return c.cached, true
}

func (c *collector) fetch(refresh bool, accountID string) (Envelope, error) {
	timeout := c.fetchTimeout
	if timeout <= 0 {
		timeout = 12 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	type outcome struct {
		snaps  []core.UsageSnapshot
		source string
		err    error
	}
	ch := make(chan outcome, 1)
	go func() {
		snaps, source, err := c.fetchSnapshots(ctx, refresh, accountID)
		ch <- outcome{snaps: snaps, source: source, err: err}
	}()
	select {
	case out := <-ch:
		if out.err != nil {
			return Envelope{}, out.err
		}
		return Envelope{
			Source:    out.source,
			Snapshots: out.snaps,
		}, nil
	case <-ctx.Done():
		timer := time.NewTimer(150 * time.Millisecond)
		defer timer.Stop()
		select {
		case out := <-ch:
			if out.err != nil {
				return Envelope{}, out.err
			}
			return Envelope{
				Source:    out.source,
				Snapshots: out.snaps,
			}, nil
		case <-timer.C:
			return Envelope{}, fmt.Errorf("serve: collecting snapshots: %w", ctx.Err())
		}
	}
}

func (c *collector) setUsageMode(mode string) {
	mode = normalizeUsageMode(mode)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.opts.UsageMode = mode
	if c.opts.Config != nil {
		cfg := *c.opts.Config
		cfg.Dashboard.UsageMode = mode
		c.opts.Config = &cfg
	}
	if c.collect == nil && !c.cachedAt.IsZero() {
		c.cached = c.decorate(Envelope{Source: c.cached.Source, Snapshots: c.cached.Snapshots})
	}
}

func (c *collector) setConfig(cfg config.Config) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.opts.Config = &cfg
	if c.collect == nil && !c.cachedAt.IsZero() {
		c.cached = c.decorate(Envelope{Source: c.cached.Source, Snapshots: c.cached.Snapshots})
	}
}

func (c *collector) setTheme(theme string) {
	theme = strings.TrimSpace(theme)
	if theme == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.meta.theme = theme
	c.opts.Theme = theme
	if c.opts.Config != nil {
		cfg := *c.opts.Config
		cfg.Theme = theme
		c.opts.Config = &cfg
	}
	if c.collect == nil && !c.cachedAt.IsZero() {
		c.cached = c.decorate(Envelope{Source: c.cached.Source, Snapshots: c.cached.Snapshots})
	}
}

func normalizeUsageMode(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), config.UsageModeUsed) {
		return config.UsageModeUsed
	}
	return config.UsageModeRemaining
}

func (c *collector) decorate(env Envelope) Envelope {
	out := env
	out.SchemaVersion = schemaVersion
	out.GeneratedAt = c.now()
	out.AgentUsageVersion = c.meta.version
	out.Theme = c.meta.theme
	out.RefreshIntervalSeconds = c.meta.refreshSeconds
	out.Catalog = c.meta.catalog
	if c.opts.UsageMode != "" {
		out.UsageMode = c.opts.UsageMode
	} else if c.opts.Config != nil && c.opts.Config.Dashboard.UsageMode != "" {
		out.UsageMode = c.opts.Config.Dashboard.UsageMode
	}
	if strings.TrimSpace(out.Source) == "" {
		if c.demo {
			out.Source = "demo"
		} else {
			out.Source = c.source
		}
	}
	out.Snapshots = stripRaw(out.Snapshots)
	views, tokens := buildViews(c.opts, out.Snapshots)
	out.Views = views
	out.ThemeTokens = tokens
	if out.UsageMode == "" {
		out.UsageMode = "remaining"
	}
	out.OkCount = 0
	out.WarnCount = 0
	out.ErrCount = 0
	for _, v := range views {
		switch v.Status {
		case core.StatusOK:
			out.OkCount++
		case core.StatusNearLimit:
			out.WarnCount++
		case core.StatusLimited, core.StatusError:
			out.ErrCount++
		}
	}
	out.ProviderCount = len(views)
	out.AvailableThemes = theme.AvailableThemeNames()
	if len(out.Snapshots) == 0 && !c.demo && strings.TrimSpace(out.Error) == "" {
		out.Error = "No usage snapshots found. No active provider accounts or telemetry records detected."
	}
	return out
}

const (
	// daemonHealthTimeout keeps the auto source's daemon probe short so it
	// falls back to direct polling quickly when the daemon is not running.
	daemonHealthTimeout    = 1500 * time.Millisecond
	daemonReadModelTimeout = 5 * time.Second
	// directFetchTimeout caps one provider Fetch, matching the daemon poll loop.
	directFetchTimeout = 8 * time.Second
)

func (c *collector) fetchSnapshots(ctx context.Context, refresh bool, accountID string) ([]core.UsageSnapshot, string, error) {
	if c.snapshotFetch != nil {
		return c.snapshotFetch(ctx, refresh, accountID)
	}
	if c.demo {
		return demoSnapshots(c.now()), "demo", nil
	}

	if c.source != "direct" && c.rt != nil {
		var frame daemon.SnapshotFrame
		if refresh {
			if accountID != "" {
				frame = c.rt.RefreshAccount(ctx, accountID)
			} else {
				frame = c.rt.Refresh(ctx)
			}
		} else {
			frame = c.rt.Read(ctx)
		}
		if len(frame.Snapshots) > 0 && daemon.SnapshotsHaveUsableData(frame.Snapshots) {
			return snapshotList(frame.Snapshots), "daemon", nil
		}
	}

	snaps, resolved, err := collectFallback(ctx, c.source)
	if err != nil {
		return nil, "", fmt.Errorf("serve: collecting snapshots: %w", err)
	}
	snapMap := make(map[string]core.UsageSnapshot, len(snaps))
	for _, s := range snaps {
		if s.AccountID != "" {
			snapMap[s.AccountID] = s
		}
	}
	return snapshotList(snapMap), resolved, nil
}

// collectFallback gathers snapshots when the view runtime had nothing usable.
// "daemon" reads only the daemon, "direct" polls providers in-process, and
// "auto" prefers a reachable daemon and falls back to polling directly.
func collectFallback(ctx context.Context, source string) ([]core.UsageSnapshot, string, error) {
	switch source {
	case "direct":
		snaps, err := collectDirect(ctx)
		return snaps, "direct", err
	case "daemon":
		snaps, err := collectDaemon(ctx)
		return snaps, "daemon", err
	case "auto":
		if daemonReachable(ctx) {
			snaps, err := collectDaemon(ctx)
			if err == nil {
				return snaps, "daemon", nil
			}
			fmt.Fprintf(os.Stderr, "serve: telemetry daemon read failed (%v); falling back to direct mode\n", err)
		}
		snaps, err := collectDirect(ctx)
		return snaps, "direct", err
	}
	return nil, source, fmt.Errorf("unsupported source %q (use auto, direct, or daemon)", source)
}

func daemonReachable(ctx context.Context) bool {
	socket := strings.TrimSpace(daemon.ResolveSocketPath())
	if socket == "" {
		return false
	}
	probeCtx, cancel := context.WithTimeout(ctx, daemonHealthTimeout)
	defer cancel()
	_, err := daemon.NewClient(socket).HealthInfo(probeCtx)
	return err == nil
}

func collectDaemon(ctx context.Context) ([]core.UsageSnapshot, error) {
	socket := strings.TrimSpace(daemon.ResolveSocketPath())
	if socket == "" {
		return nil, errors.New("daemon socket path is not configured")
	}
	client := daemon.NewClient(socket)

	probeCtx, cancel := context.WithTimeout(ctx, daemonHealthTimeout)
	_, err := client.HealthInfo(probeCtx)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("daemon unreachable at %s: %w (start it with 'agentusage daemon install' or rerun with --source direct)", socket, err)
	}

	req, err := daemon.BuildReadModelRequestFromConfig()
	if err != nil {
		return nil, fmt.Errorf("building read-model request: %w", err)
	}
	readCtx, readCancel := context.WithTimeout(ctx, daemonReadModelTimeout)
	defer readCancel()
	snaps, err := client.ReadModel(readCtx, req)
	if err != nil {
		return nil, fmt.Errorf("reading snapshots from daemon: %w", err)
	}
	return snapshotList(snaps), nil
}

// collectDirect resolves accounts (manual, auto-detected and stored
// credentials) and fetches each one once, in parallel.
func collectDirect(ctx context.Context) ([]core.UsageSnapshot, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, fmt.Errorf("loading config: %w", err)
	}
	accounts := daemon.ResolveAccounts(&cfg)
	if len(accounts) == 0 {
		return nil, nil
	}
	byID := make(map[string]core.UsageProvider)
	for _, p := range providers.AllProviders() {
		byID[p.ID()] = p
	}
	return fetchAll(ctx, accounts, byID), nil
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
			if len(snap.Raw) > 0 {
				snap.EnsureMaps()
				for k, v := range snap.Raw {
					if _, ok := snap.Attributes[k]; !ok && k != "" && v != "" {
						snap.Attributes[k] = v
					}
				}
			}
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

// buildViews builds the dashboard panels and the active theme palette.
func buildViews(opts Options, snaps []core.UsageSnapshot) ([]view.Account, ThemeTokens) {
	cfg := configOrDefault(opts)
	if name := strings.TrimSpace(core.FirstNonEmpty(opts.Theme, cfg.Theme)); name != "" {
		theme.SetThemeByName(name)
	}
	vo := view.OptionsFromConfig(cfg)
	if opts.Now != nil {
		vo.Now = opts.Now()
	}
	return view.BuildAll(view.Visible(cfg, snaps), vo), themeTokens(theme.ActiveTheme())
}

func themeTokens(t theme.Theme) ThemeTokens {
	return ThemeTokens{
		Name: t.Name, Icon: t.Icon,
		Base: t.Base, Mantle: t.Mantle,
		Surface0: t.Surface0, Surface1: t.Surface1, Surface2: t.Surface2,
		Text: t.Text, Subtext: t.Subtext, Dim: t.Dim,
		Accent: t.Accent, Blue: t.Blue, Sapphire: t.Sapphire,
		Green: t.Green, Yellow: t.Yellow, Red: t.Red, Peach: t.Peach,
		Teal: t.Teal, Lavender: t.Lavender, Mauve: t.Mauve,
	}
}

func configOrDefault(opts Options) config.Config {
	if opts.Config != nil {
		return *opts.Config
	}
	cfg := config.DefaultConfig()
	if opts.Theme != "" {
		cfg.Theme = opts.Theme
	}
	if opts.UsageMode != "" {
		cfg.Dashboard.UsageMode = opts.UsageMode
	}
	if opts.WarnThreshold > 0 {
		cfg.UI.WarnThreshold = opts.WarnThreshold
	}
	if opts.CritThreshold > 0 {
		cfg.UI.CritThreshold = opts.CritThreshold
	}
	if opts.RefreshSeconds > 0 {
		cfg.UI.RefreshIntervalSeconds = opts.RefreshSeconds
	}
	return cfg
}

func providerCatalog() []CatalogEntry {
	all := providers.AllProviders()
	out := make([]CatalogEntry, 0, len(all))
	for _, p := range all {
		name := p.Describe().Name
		if name == "" {
			name = p.ID()
		}
		out = append(out, CatalogEntry{ID: p.ID(), Name: name})
	}
	return out
}

// stripRaw returns a deep-cloned snapshot list with Raw maps cleared.
// Provider probes sometimes stash credential hints there.
func stripRaw(snaps []core.UsageSnapshot) []core.UsageSnapshot {
	if len(snaps) == 0 {
		return []core.UsageSnapshot{}
	}
	out := make([]core.UsageSnapshot, len(snaps))
	for i, snap := range snaps {
		clone := snap.DeepClone()
		clone.Raw = nil
		out[i] = clone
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
