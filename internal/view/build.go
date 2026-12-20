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
		Message:      strings.TrimSpace(snap.Message),
		Plan:         planName(snap),
		UpdatedAt:    snap.Timestamp,
	}
	a.Gauges = b.gauges()
	a.Sections = b.sections()
	a.Trend = b.trend()
	a.Resets = b.allResets(a.Gauges)
	a.Info = infoRows(snap)
	if a.StaleFor = staleFor(snap, b.now); a.StaleFor != "" {
		note := "Quota numbers are " + a.StaleFor + " old"
		if a.Message != "" {
			note += " · " + a.Message
		}
		a.Message = note
	}
	a.Badge, a.Tone = badge(a)
	a.Summary = summary(a)
	return a
}

type builder struct {
	snap      core.UsageSnapshot
	widget    core.DashboardWidget
	opt       Options
	now       time.Time
	hideCosts bool
	// used marks metric keys already shown, so "Other" lists only the rest.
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

func (b *builder) sections() []Section {
	var out []Section
	add := func(title string, rows []Row) {
		if len(rows) > 0 {
			out = append(out, Section{Title: title, Rows: rows})
		}
	}
	if b.widget.QuotaOnly {
		add("Resets", b.resets())
		return out
	}
	if !b.hideCosts {
		add("Spending", b.spending())
	}
	add("Models", b.models())
	if b.widget.ShowClientComposition {
		add(core.FirstNonEmpty(b.widget.ClientCompositionHeading, "Clients"), b.clients())
	}
	add("Projects", b.projects())
	add("Providers", b.providerRows(core.ExtractProviderBreakdown))
	add("Hosting", b.providerRows(core.ExtractUpstreamProviderBreakdown))
	add("Tools", b.prefixShares("tool_", "calls"))
	add("Languages", b.prefixShares("lang_", "requests"))
	add("Other", b.other())
	add("Resets", b.resets())
	return out
}

var costRows = []struct{ key, label string }{
	{"today_api_cost", "Today"},
	{"today_cost", "Today"},
	{"5h_block_cost", "This 5h block"},
	{"7d_api_cost", "Last 7 days"},
	{"window_cost", "This window"},
	{"monthly_spend", "This month"},
	{"all_time_api_cost", "All time"},
	{"total_cost_usd", "Total"},
}

func (b *builder) spending() []Row {
	var rows []Row
	seen := map[string]bool{}
	for _, c := range costRows {
		met, ok := b.snap.Metrics[c.key]
		if !ok || met.Used == nil || *met.Used == 0 {
			continue
		}
		b.used[c.key] = true
		if seen[c.label] {
			continue
		}
		seen[c.label] = true
		rows = append(rows, Row{Label: c.label, Value: formatUSD(*met.Used), Note: windowNote(met.Window)})
	}
	if s := core.ExtractAnalyticsCostSummary(b.snap); s.BurnRateUSD > 0 {
		rows = append(rows, Row{Label: "Burn rate", Value: formatUSD(s.BurnRateUSD) + "/h"})
	}
	if met, ok := b.snap.Metrics["credit_balance"]; ok && met.Remaining != nil {
		b.used["credit_balance"] = true
		v := formatUSD(*met.Remaining)
		if met.Limit != nil {
			v += " / " + formatUSD(*met.Limit)
		}
		rows = append(rows, Row{Label: "Credit balance", Value: v})
	}
	if met, ok := b.snap.Metrics["spend_limit"]; ok && met.Limit != nil && met.Used != nil {
		b.used["spend_limit"] = true
		rows = append(rows, Row{Label: "Spend limit", Value: formatUSD(*met.Used) + " / " + formatUSD(*met.Limit)})
	}
	return rows
}

func (b *builder) markUsed(keys map[string]bool) {
	for k := range keys {
		b.used[k] = true
	}
}

func (b *builder) models() []Row {
	entries, keys := core.ExtractModelBreakdown(b.snap)
	b.markUsed(keys)
	var total float64
	for _, e := range entries {
		total += e.TotalTokens()
	}
	rows := make([]Row, 0, len(entries))
	for _, e := range entries {
		parts := []string{}
		if t := e.TotalTokens(); t > 0 {
			parts = append(parts, formatTokens(t))
		}
		if e.Requests > 0 {
			parts = append(parts, formatCount(e.Requests, "req"))
		}
		if !b.hideCosts && e.Cost > 0 {
			parts = append(parts, formatUSD(e.Cost))
		}
		if len(parts) == 0 {
			continue
		}
		rows = append(rows, Row{Label: modelName(e.Name), Value: strings.Join(parts, " · "), Share: share(e.TotalTokens(), total)})
	}
	return rows
}

func (b *builder) clients() []Row {
	entries, keys := core.ExtractClientBreakdown(b.snap)
	b.markUsed(keys)
	var total float64
	for _, e := range entries {
		total += e.Total
	}
	rows := make([]Row, 0, len(entries))
	for _, e := range entries {
		parts := []string{}
		if e.Total > 0 {
			parts = append(parts, formatTokens(e.Total))
		}
		if e.Requests > 0 {
			parts = append(parts, formatCount(e.Requests, "req"))
		}
		if e.Sessions > 0 {
			parts = append(parts, formatCount(e.Sessions, "sessions"))
		}
		if len(parts) == 0 {
			continue
		}
		rows = append(rows, Row{Label: titleName(e.Name), Value: strings.Join(parts, " · "), Share: share(e.Total, total)})
	}
	return rows
}

func (b *builder) projects() []Row {
	entries, keys := core.ExtractProjectUsage(b.snap)
	b.markUsed(keys)
	var total float64
	for _, e := range entries {
		total += e.Requests
	}
	rows := make([]Row, 0, len(entries))
	for _, e := range entries {
		if e.Requests <= 0 {
			continue
		}
		note := ""
		if e.Requests1d > 0 {
			note = formatCount(e.Requests1d, "today")
		}
		rows = append(rows, Row{Label: e.Name, Value: formatCount(e.Requests, "req"), Note: note, Share: share(e.Requests, total)})
	}
	return rows
}

func (b *builder) providerRows(extract func(core.UsageSnapshot) ([]core.ProviderBreakdownEntry, map[string]bool)) []Row {
	entries, keys := extract(b.snap)
	b.markUsed(keys)
	var total float64
	for _, e := range entries {
		total += e.TotalTokens()
	}
	rows := make([]Row, 0, len(entries))
	for _, e := range entries {
		parts := []string{}
		if t := e.TotalTokens(); t > 0 {
			parts = append(parts, formatTokens(t))
		}
		if e.Requests > 0 {
			parts = append(parts, formatCount(e.Requests, "req"))
		}
		if !b.hideCosts && e.Cost > 0 {
			parts = append(parts, formatUSD(e.Cost))
		}
		if len(parts) == 0 {
			continue
		}
		rows = append(rows, Row{Label: titleName(e.Name), Value: strings.Join(parts, " · "), Share: share(e.TotalTokens(), total)})
	}
	return rows
}

// toolAggregates are tool_* metrics that summarize rather than name a tool.
var toolAggregates = map[string]bool{
	"tool_calls_total": true, "tool_calls_today": true, "tool_completed": true,
	"tool_errored": true, "tool_cancelled": true, "tool_success_rate": true,
}

// prefixShares lists per-name counters such as tool_bash or lang_go.
func (b *builder) prefixShares(prefix, unit string) []Row {
	type entry struct {
		name  string
		value float64
	}
	var entries []entry
	var total float64
	for key, met := range b.snap.Metrics {
		if !strings.HasPrefix(key, prefix) || b.used[key] {
			continue
		}
		if prefix == "tool_" && toolAggregates[key] {
			continue
		}
		b.used[key] = true
		if strings.HasSuffix(key, "_today") || met.Used == nil || *met.Used <= 0 {
			continue
		}
		entries = append(entries, entry{strings.TrimPrefix(key, prefix), *met.Used})
		total += *met.Used
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].value != entries[j].value {
			return entries[i].value > entries[j].value
		}
		return entries[i].name < entries[j].name
	})
	rows := make([]Row, 0, len(entries))
	for _, e := range entries {
		rows = append(rows, Row{Label: titleName(e.name), Value: formatCount(e.value, unit), Share: share(e.value, total)})
	}
	return rows
}

// other lists every remaining metric the widget doesn't hide.
func (b *builder) other() []Row {
	var rows []Row
	for _, key := range core.SortedStringKeys(b.snap.Metrics) {
		met := b.snap.Metrics[key]
		if b.used[key] || b.hidden(key) || b.duplicatesGauge(met) {
			continue
		}
		value, ok := b.metricValue(met)
		if !ok {
			continue
		}
		rows = append(rows, Row{Label: core.MetricLabel(b.widget, key), Value: value, Note: windowNote(met.Window)})
	}
	return rows
}

func (b *builder) hidden(key string) bool {
	for _, k := range b.widget.HideMetricKeys {
		if k == key {
			return true
		}
	}
	for _, p := range b.widget.HideMetricPrefixes {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

// duplicatesGauge reports whether met is an alias of a metric already drawn
// as a gauge (providers copy quotas under compatibility keys).
func (b *builder) duplicatesGauge(met core.Metric) bool {
	if met.Unit != "%" && met.Limit == nil {
		return false
	}
	for _, key := range b.widget.GaugePriority {
		if !b.used[key] {
			continue
		}
		g := b.snap.Metrics[key]
		if ptrEq(g.Used, met.Used) && ptrEq(g.Limit, met.Limit) && ptrEq(g.Remaining, met.Remaining) && g.Window == met.Window {
			return true
		}
	}
	return false
}

func ptrEq(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (b *builder) metricValue(met core.Metric) (string, bool) {
	unit := strings.ToLower(met.Unit)
	switch {
	case met.Used != nil && met.Limit != nil && *met.Limit > 0 && unit != "%":
		if unit == "usd" {
			if b.hideCosts {
				return "", false
			}
			return formatUSD(*met.Used) + " / " + formatUSD(*met.Limit), true
		}
		return formatNumber(*met.Used) + " / " + formatNumber(*met.Limit) + unitSuffix(unit), true
	case met.Used != nil:
		if *met.Used == 0 {
			return "", false
		}
		switch unit {
		case "usd":
			if b.hideCosts {
				return "", false
			}
			return formatUSD(*met.Used), true
		case "tokens":
			return formatTokens(*met.Used), true
		case "%":
			return formatPercent(*met.Used) + "%", true
		}
		return countWithUnit(*met.Used, unit), true
	case met.Remaining != nil:
		if unit == "usd" {
			if b.hideCosts {
				return "", false
			}
			return formatUSD(*met.Remaining) + " left", true
		}
		return formatNumber(*met.Remaining) + unitSuffix(unit) + " left", true
	}
	return "", false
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

// resets is the "Resets" section: resets that no gauge already shows.
func (b *builder) resets() []Row {
	var rows []Row
	for _, r := range b.extraResets() {
		tone := ToneOK
		if r.Urgent {
			tone = ToneWarn
		}
		rows = append(rows, Row{Label: r.Title, Value: "in " + r.In, Note: r.At.Local().Format("Jan 2 15:04"), Tone: tone})
	}
	return rows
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

// trend picks the most meaningful daily series for a sparkline.
func (b *builder) trend() *Trend {
	candidates := []struct {
		keys  []string
		label string
		money bool
	}{
		{[]string{"analytics_cost", "cost", "cost_usd"}, "Daily cost", true},
		{[]string{"analytics_tokens", "tokens"}, "Daily tokens", false},
		{[]string{"analytics_requests", "requests"}, "Daily requests", false},
	}
	for _, c := range candidates {
		if c.money && b.hideCosts {
			continue
		}
		for _, key := range c.keys {
			pts := b.snap.DailySeries[key]
			if len(pts) < 2 {
				continue
			}
			if len(pts) > 30 {
				pts = pts[len(pts)-30:]
			}
			var sum float64
			for _, p := range pts {
				sum += p.Value
			}
			if sum <= 0 {
				continue
			}
			total := formatNumber(sum)
			if c.money {
				total = formatUSD(sum)
			}
			return &Trend{Label: c.label, Total: total, Points: pts}
		}
	}
	return nil
}

func infoRows(snap core.UsageSnapshot) []Row {
	var rows []Row
	for _, key := range core.SortedStringKeys(snap.Attributes) {
		if v := strings.TrimSpace(snap.Attributes[key]); v != "" {
			rows = append(rows, Row{Label: core.PrettifyMetricKey(key), Value: v})
		}
	}
	for _, key := range core.SortedStringKeys(snap.Diagnostics) {
		if v := strings.TrimSpace(snap.Diagnostics[key]); v != "" {
			rows = append(rows, Row{Label: core.PrettifyMetricKey(key), Value: v, Tone: ToneWarn})
		}
	}
	return rows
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

// summary is the one-line roster description of an account.
func summary(a Account) string {
	if g, ok := a.Tightest(); ok {
		return g.Label + " · " + g.Caption
	}
	for _, s := range a.Sections {
		if s.Title == "Spending" && len(s.Rows) > 0 {
			return s.Rows[0].Value + " " + strings.ToLower(s.Rows[0].Label)
		}
	}
	return a.Message
}

func share(v, total float64) float64 {
	if total <= 0 || v <= 0 {
		return 0
	}
	return v / total
}

func windowNote(window string) string {
	switch strings.TrimSpace(window) {
	case "", "all_time", "all-time", "current_period", "current":
		return ""
	}
	return strings.TrimSpace(window)
}
