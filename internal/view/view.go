// Package view turns provider usage snapshots into display-ready panels.
//
// It is the single place that decides what an account panel shows: quota
// gauges, resets, the plan and a short error. The terminal
// dashboard (internal/tui) and the web dashboard (internal/webserve) both
// render these structs, so the two always show the same information.
package view

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers"
)

// Tone is the severity colour of a value.
type Tone string

const (
	ToneOK   Tone = "ok"
	ToneWarn Tone = "warn"
	ToneCrit Tone = "crit"
	ToneDim  Tone = "dim"
)

// Account is everything a dashboard shows for one provider account.
type Account struct {
	Key          string      `json:"key"`
	ProviderID   string      `json:"provider_id"`
	ProviderName string      `json:"provider_name"`
	AccountID    string      `json:"account_id"`
	Status       core.Status `json:"status"`
	Badge        string      `json:"badge"`
	Tone         Tone        `json:"tone"`
	Plan         string      `json:"plan,omitempty"`
	// Balance is the prepaid credit left ("$34.20"), for pay-as-you-go providers.
	Balance string `json:"balance,omitempty"`
	// Error says in one line what needs attention; empty when all is well.
	Error     string    `json:"error,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
	// StaleFor is the age of the quota numbers ("3h 20m") when the provider is
	// reusing saved ones because live fetches fail; empty when they're live.
	StaleFor string `json:"stale_for,omitempty"`

	Gauges []Gauge `json:"gauges,omitempty"`
	// Resets lists every upcoming reset (quota windows and billing cycles),
	// soonest first.
	Resets []Reset `json:"resets,omitempty"`
}

// Reset is one upcoming reset, such as the 5h window or a billing cycle.
type Reset struct {
	// Label is short for chips: "5h", "7d", "30d", or the metric label.
	Label  string    `json:"label"`
	Title  string    `json:"title"` // full label, e.g. "Usage 5h"
	In     string    `json:"in"`    // "1h 58m"
	At     time.Time `json:"at"`
	Urgent bool      `json:"urgent,omitempty"` // under an hour away
}

// UpdatedAgo is how long ago the usage numbers were pulled: "4m ago".
func (a Account) UpdatedAgo() string {
	age := time.Since(a.UpdatedAt)
	if age < time.Minute {
		return "just now"
	}
	return formatDuration(age) + " ago"
}

// Gauge is one quota window, such as "Usage 5h".
type Gauge struct {
	Key         string  `json:"key"`
	Label       string  `json:"label"`
	UsedPercent float64 `json:"used_percent"`
	// Percent is the value to draw: used or remaining, per the usage mode.
	Percent float64   `json:"percent"`
	Caption string    `json:"caption"`
	ResetAt time.Time `json:"reset_at,omitempty"`
	ResetIn string    `json:"reset_in,omitempty"`
	// Window is the short period name ("5h", "7d", "30d") when known.
	Window string `json:"window,omitempty"`
	Tone   Tone   `json:"tone"`
}

// RemainingPercent is the share of the window still available.
func (g Gauge) RemainingPercent() float64 { return 100 - g.UsedPercent }

// Tightest returns the gauge with the least remaining headroom.
func (a Account) Tightest() (Gauge, bool) {
	if len(a.Gauges) == 0 {
		return Gauge{}, false
	}
	best := a.Gauges[0]
	for _, g := range a.Gauges[1:] {
		if g.UsedPercent > best.UsedPercent {
			best = g
		}
	}
	return best, true
}

// BuildAll builds panels for snaps, preserving order.
func BuildAll(snaps []core.UsageSnapshot, opt Options) []Account {
	out := make([]Account, 0, len(snaps))
	for _, s := range snaps {
		out = append(out, Build(s, opt))
	}
	return out
}

// Build turns one snapshot into a panel.
func Build(snap core.UsageSnapshot, opt Options) Account {
	widget := Widget(snap.ProviderID)
	hideCosts := opt.HideCosts(snap)
	b := builder{snap: snap, widget: widget, opt: opt, now: opt.now(), hideCosts: hideCosts, used: map[string]bool{}}

	a := Account{
		Key:          snap.ProviderID + ":" + snap.AccountID,
		ProviderID:   snap.ProviderID,
		ProviderName: ProviderName(snap.ProviderID),
		AccountID:    snap.AccountID,
		Status:       core.EffectiveStatus(snap),
		Plan:         planName(snap),
		UpdatedAt:    snap.Timestamp,
	}
	a.Gauges = b.gauges()
	a.Balance = b.balance()
	a.Resets = b.allResets(a.Gauges)
	a.StaleFor = staleFor(snap, b.now)
	a.Error = errorLine(a, snap.Message)
	a.Badge, a.Tone = badge(a)
	return a
}

type builder struct {
	snap      core.UsageSnapshot
	widget    core.DashboardWidget
	opt       Options
	now       time.Time
	hideCosts bool
	// used marks metric keys drawn as gauges.
	used map[string]bool
}

// gauges lists the provider's quota windows in widget priority order.
func (b *builder) gauges() []Gauge {
	var out []Gauge
	for _, key := range b.widget.GaugePriority {
		met, ok := b.snap.Metrics[key]
		if !ok {
			continue
		}
		usedPct := core.MetricUsedPercent(key, met)
		if usedPct < 0 {
			continue
		}
		b.used[key] = true
		resetAt := resetFor(b.snap, key)
		if !resetAt.IsZero() && !resetAt.After(b.now) {
			usedPct = 0 // the window rolled over since the last poll
		}
		usedPct = math.Max(0, math.Min(100, usedPct))
		g := Gauge{
			Key:         key,
			Label:       gaugeLabel(b.widget, key, met),
			UsedPercent: usedPct,
			Percent:     100 - usedPct,
			Caption:     fmt.Sprintf("%s%% left", formatPercent(100-usedPct)),
			ResetAt:     resetAt,
			Window:      shortWindow(key, met.Window),
			Tone:        b.opt.remainingTone(100 - usedPct),
		}
		if b.opt.UsedMode {
			g.Percent = usedPct
			g.Caption = fmt.Sprintf("%s%% used", formatPercent(usedPct))
		}
		if resetAt.After(b.now) {
			g.ResetIn = formatDuration(resetAt.Sub(b.now))
		}
		out = append(out, g)
	}
	return out
}

func resetFor(snap core.UsageSnapshot, key string) time.Time {
	if t, ok := snap.Resets[key]; ok {
		return t
	}
	return snap.Resets[key+"_reset"]
}

func gaugeLabel(widget core.DashboardWidget, key string, met core.Metric) string {
	if strings.HasPrefix(key, "rate_limit_") && met.Window != "" {
		if _, overridden := widget.MetricLabelOverrides[key]; !overridden {
			return "Usage " + met.Window
		}
	}
	return core.MetricLabel(widget, key)
}

// balanceKeys are the metrics providers report prepaid credit under.
var balanceKeys = []string{"credit_balance", "total_balance", "console_balance", "balance"}

func (b *builder) balance() string {
	if b.hideCosts {
		return ""
	}
	for _, key := range balanceKeys {
		met, ok := b.snap.Metrics[key]
		if !ok || met.Remaining == nil {
			continue
		}
		if unit := strings.ToUpper(met.Unit); unit != "" && unit != "USD" {
			return fmt.Sprintf("%.2f %s", *met.Remaining, unit)
		}
		return formatUSD(*met.Remaining)
	}
	return ""
}

// extraResets lists reset times not already shown on a gauge, such as
// billing cycles.
func (b *builder) extraResets() []Reset {
	onGauge := map[string]bool{}
	gaugeTimes := map[int64]bool{}
	for _, key := range b.widget.GaugePriority {
		if b.used[key] {
			onGauge[key] = true
			onGauge[key+"_reset"] = true
			if t := resetFor(b.snap, key); !t.IsZero() {
				gaugeTimes[t.Unix()/60] = true
			}
		}
	}
	var out []Reset
	for _, key := range slices.Sorted(maps.Keys(b.snap.Resets)) {
		t := b.snap.Resets[key]
		if onGauge[key] || t.IsZero() || !t.After(b.now) || gaugeTimes[t.Unix()/60] {
			continue
		}
		title := core.MetricLabel(b.widget, key)
		out = append(out, b.reset(core.FirstNonEmpty(shortWindow(key, ""), title), title, t))
	}
	return out
}

func (b *builder) reset(label, title string, at time.Time) Reset {
	in := at.Sub(b.now)
	return Reset{Label: label, Title: title, In: formatDuration(in), At: at, Urgent: in < time.Hour}
}

// allResets merges gauge resets with other reset times, soonest first.
func (b *builder) allResets(gauges []Gauge) []Reset {
	var out []Reset
	for _, g := range gauges {
		if g.ResetAt.After(b.now) {
			out = append(out, b.reset(core.FirstNonEmpty(g.Window, g.Label), g.Label, g.ResetAt))
		}
	}
	out = append(out, b.extraResets()...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	// Providers often report one reset under several keys; show it once.
	seen := map[string]bool{}
	uniq := out[:0]
	for _, r := range out {
		k := strconv.FormatInt(r.At.Unix()/60, 10)
		if !seen[k] {
			seen[k] = true
			uniq = append(uniq, r)
		}
	}
	return uniq
}

// shortWindow names a quota period compactly ("5h", "7d", "30d") from its
// metric key and window, or "" when it can't tell.
func shortWindow(key, window string) string {
	s := strings.ToLower(key + " " + window)
	switch {
	case strings.Contains(s, "5h"), strings.Contains(s, "five_hour"), strings.Contains(s, "5-hour"), strings.Contains(s, "primary"), strings.Contains(s, "block"):
		return "5h"
	case strings.Contains(s, "7d"), strings.Contains(s, "seven_day"), strings.Contains(s, "week"), strings.Contains(s, "secondary"):
		return "7d"
	case strings.Contains(s, "30d"), strings.Contains(s, "month"), strings.Contains(s, "billing"), strings.Contains(s, "cycle"):
		return "30d"
	case strings.Contains(s, "24h"), strings.Contains(s, "daily"), strings.Contains(s, "1d"):
		return "1d"
	}
	return ""
}

func planName(snap core.UsageSnapshot) string {
	for _, key := range []string{"plan_tier", "plan_type", "plan", "plan_name", "membership_type"} {
		if v := strings.TrimSpace(snap.Attributes[key]); v != "" {
			return strings.ToUpper(v[:1]) + v[1:]
		}
		if v := strings.TrimSpace(snap.Raw[key]); v != "" {
			return strings.ToUpper(v[:1]) + v[1:]
		}
	}
	return ""
}

// staleAfter lets a failed poll or two pass before quotas are called stale.
const staleAfter = 5 * time.Minute

// staleFor returns the age of reused quota numbers, or "" when they're live.
func staleFor(snap core.UsageSnapshot, now time.Time) string {
	asOf, err := time.Parse(time.RFC3339, snap.Diagnostics[core.DiagnosticQuotaAsOf])
	if err != nil || now.Sub(asOf) < staleAfter {
		return ""
	}
	return formatDuration(now.Sub(asOf))
}

func badge(a Account) (string, Tone) {
	if a.StaleFor != "" && a.Status != core.StatusAuth && a.Status != core.StatusError {
		return "STALE " + a.StaleFor, ToneWarn
	}
	switch a.Status {
	case core.StatusOK:
		if g, ok := a.Tightest(); ok && g.Tone != ToneOK {
			return "LOW", ToneWarn
		}
		return "OK", ToneOK
	case core.StatusNearLimit:
		return "LOW", ToneWarn
	case core.StatusLimited:
		if g, ok := a.Tightest(); ok && g.RemainingPercent() <= 0.5 {
			return strings.ToUpper(g.Label) + " LIMIT", ToneCrit
		}
		return "LIMIT", ToneCrit
	case core.StatusAuth:
		return "SIGN IN", ToneWarn
	case core.StatusError:
		return "ERROR", ToneCrit
	case core.StatusUnsupported:
		return "N/A", ToneDim
	default:
		return "…", ToneDim
	}
}

const maxErrorLen = 160

// errorLine is the short note shown on a row that needs attention. Healthy
// accounts have none.
func errorLine(a Account, message string) string {
	msg := strings.Join(strings.Fields(message), " ")
	switch {
	case a.StaleFor != "":
		note := "Quota numbers are " + a.StaleFor + " old"
		if msg != "" {
			note += " · " + msg
		}
		msg = note
	case a.Status == core.StatusLimited && anyExhausted(a.Gauges):
		return "" // the empty bar already says it
	case a.Status == core.StatusAuth, a.Status == core.StatusError,
		a.Status == core.StatusLimited, a.Status == core.StatusUnsupported:
	default:
		return ""
	}
	if r := []rune(msg); len(r) > maxErrorLen {
		msg = string(r[:maxErrorLen-1]) + "…"
	}
	return msg
}

func anyExhausted(gauges []Gauge) bool {
	for _, g := range gauges {
		if g.UsedPercent >= 100 {
			return true
		}
	}
	return false
}

func formatUSD(v float64) string {
	switch {
	case math.Abs(v) >= 1000:
		return "$" + formatNumber(v)
	case math.Abs(v) >= 0.01 || v == 0:
		return fmt.Sprintf("$%.2f", v)
	default:
		return fmt.Sprintf("$%.4f", v)
	}
}

// formatNumber renders a count compactly: 950, 12.3k, 4.5M.
func formatNumber(v float64) string {
	a := math.Abs(v)
	switch {
	case a >= 1e9:
		return trimZero(fmt.Sprintf("%.1f", v/1e9)) + "B"
	case a >= 1e6:
		return trimZero(fmt.Sprintf("%.1f", v/1e6)) + "M"
	case a >= 1e3:
		return trimZero(fmt.Sprintf("%.1f", v/1e3)) + "k"
	case a == math.Trunc(a):
		return strconv.FormatFloat(v, 'f', 0, 64)
	default:
		return trimZero(fmt.Sprintf("%.2f", v))
	}
}

func formatPercent(p float64) string {
	if p >= 10 || p == math.Trunc(p) {
		return strconv.FormatFloat(math.Round(p), 'f', 0, 64)
	}
	return trimZero(fmt.Sprintf("%.1f", p))
}

func trimZero(s string) string {
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return s
}

// formatDuration renders a countdown with its two largest units: 9d 4h, 1h 4m.
func formatDuration(d time.Duration) string {
	if d < time.Minute {
		return "<1m"
	}
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	mins := int(d.Minutes()) % 60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, mins)
	default:
		return fmt.Sprintf("%dm", mins)
	}
}

// Options carries the dashboard settings that affect what is shown.
type Options struct {
	// UsedMode draws gauges as used percent instead of remaining.
	UsedMode bool
	// WarnThreshold and CritThreshold are remaining fractions (e.g. 0.20).
	WarnThreshold float64
	CritThreshold float64
	Now           time.Time

	hideCostsGlobal    *bool
	hideCostsByAccount map[string]*bool
}

// OptionsFromConfig derives display options from the user's config.
func OptionsFromConfig(cfg config.Config) Options {
	o := Options{
		UsedMode:           cfg.Dashboard.UsageMode == config.UsageModeUsed,
		WarnThreshold:      cfg.UI.WarnThreshold,
		CritThreshold:      cfg.UI.CritThreshold,
		hideCostsGlobal:    cfg.Dashboard.HideCosts,
		hideCostsByAccount: map[string]*bool{},
	}
	for _, p := range cfg.Dashboard.Providers {
		if p.AccountID != "" {
			o.hideCostsByAccount[p.AccountID] = p.HideCosts
		}
	}
	return o
}

func (o Options) now() time.Time {
	if o.Now.IsZero() {
		return time.Now()
	}
	return o.Now
}

func (o Options) thresholds() (warn, crit float64) {
	warn, crit = o.WarnThreshold, o.CritThreshold
	if warn <= 0 {
		warn = 0.20
	}
	if crit <= 0 {
		crit = 0.05
	}
	return warn, crit
}

// HideCosts reports whether dollar figures are suppressed for snap.
func (o Options) HideCosts(snap core.UsageSnapshot) bool {
	return core.ResolveHideCosts(snap, o.hideCostsByAccount[snap.AccountID], o.hideCostsGlobal)
}

// remainingTone colours a quota by how much of it is left.
func (o Options) remainingTone(remainingPct float64) Tone {
	warn, crit := o.thresholds()
	switch {
	case remainingPct <= crit*100:
		return ToneCrit
	case remainingPct <= warn*100:
		return ToneWarn
	default:
		return ToneOK
	}
}

var (
	providerInfoOnce sync.Once
	providerWidgets  map[string]core.DashboardWidget
	providerNames    map[string]string
)

func loadProviderInfo() {
	providerInfoOnce.Do(func() {
		providerWidgets = map[string]core.DashboardWidget{}
		providerNames = map[string]string{}
		for _, p := range providers.AllProviders() {
			providerWidgets[p.ID()] = p.DashboardWidget()
			providerNames[p.ID()] = core.FirstNonEmpty(p.Describe().Name, p.ID())
		}
	})
}

// Widget returns the provider's dashboard widget definition.
func Widget(providerID string) core.DashboardWidget {
	loadProviderInfo()
	if w, ok := providerWidgets[providerID]; ok {
		return w
	}
	return core.DefaultDashboardWidget()
}

// ProviderName returns the provider's display name.
func ProviderName(providerID string) string {
	loadProviderInfo()
	return core.FirstNonEmpty(providerNames[providerID], providerID)
}

// Visible returns the snapshots the dashboard should show, in display order:
// configured accounts first (in dashboard order), then any others by ID.
// Accounts hidden in the dashboard settings are dropped.
func Visible(cfg config.Config, snaps []core.UsageSnapshot) []core.UsageSnapshot {
	enabled := map[string]bool{}
	rank := map[string]int{}
	next := 0
	for _, p := range cfg.Dashboard.Providers {
		if p.AccountID == "" {
			continue
		}
		enabled[p.AccountID] = p.Enabled
		if _, ok := rank[p.AccountID]; !ok {
			rank[p.AccountID] = next
			next++
		}
	}
	for _, a := range core.MergeAccounts(cfg.Accounts, cfg.AutoDetectedAccounts) {
		if _, ok := rank[a.ID]; !ok && a.ID != "" {
			rank[a.ID] = next
			next++
		}
	}

	out := make([]core.UsageSnapshot, 0, len(snaps))
	for _, s := range snaps {
		id := strings.TrimSpace(s.AccountID)
		if id == "" {
			continue
		}
		if on, ok := enabled[id]; ok && !on {
			continue
		}
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool {
		ri, iok := rank[out[i].AccountID]
		rj, jok := rank[out[j].AccountID]
		switch {
		case iok && jok:
			return ri < rj
		case iok != jok:
			return iok
		default:
			return out[i].AccountID < out[j].AccountID
		}
	})
	return out
}

// OrderByProvider groups accounts by provider. Providers named in order come
// first, in that order; the rest follow in first-seen order. Account order
// within a provider is kept.
func OrderByProvider(accounts []Account, order []string) []Account {
	rank := map[string]int{}
	for _, id := range order {
		if id = strings.TrimSpace(id); id != "" {
			if _, ok := rank[id]; !ok {
				rank[id] = len(rank)
			}
		}
	}
	var providers []string
	byProvider := map[string][]Account{}
	for _, a := range accounts {
		if _, ok := byProvider[a.ProviderID]; !ok {
			providers = append(providers, a.ProviderID)
		}
		byProvider[a.ProviderID] = append(byProvider[a.ProviderID], a)
	}
	before := func(a, b string) bool {
		ra, aok := rank[a]
		rb, bok := rank[b]
		if aok && bok {
			return ra < rb
		}
		return aok && !bok
	}
	for i := 1; i < len(providers); i++ { // stable insertion sort
		for j := i; j > 0 && before(providers[j], providers[j-1]); j-- {
			providers[j], providers[j-1] = providers[j-1], providers[j]
		}
	}
	out := make([]Account, 0, len(accounts))
	for _, p := range providers {
		out = append(out, byProvider[p]...)
	}
	return out
}
