package view

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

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
	for _, key := range core.SortedStringKeys(b.snap.Resets) {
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
