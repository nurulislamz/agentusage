// Package view decides what both dashboards show, so that they always agree.
package view

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers"
)

// Tone is the colour of a value.
type Tone string

const (
	ToneOK   Tone = "ok"
	ToneWarn Tone = "warn"
	ToneCrit Tone = "crit"
	ToneDim  Tone = "dim"
)

// Account is one account as the dashboards show it.
type Account struct {
	Key          string      `json:"key"`
	ProviderID   string      `json:"provider_id"`
	ProviderName string      `json:"provider_name"`
	AccountID    string      `json:"account_id"`
	Status       core.Status `json:"status"`
	Badge        string      `json:"badge"`
	Tone         Tone        `json:"tone"`
	Plan         string      `json:"plan,omitempty"`
	Error        string      `json:"error,omitempty"`     // what needs attention, in one line
	UpdatedAt    time.Time   `json:"updated_at"`          // zero before the first reading
	StaleFor     string      `json:"stale_for,omitempty"` // the age of numbers that can't be renewed
	Gauges       []Gauge     `json:"gauges,omitempty"`
	Resets       []Reset     `json:"resets,omitempty"` // soonest first
}

// Gauge is one quota window.
type Gauge struct {
	Key         string    `json:"key"`
	Title       string    `json:"-"`     // "Gemini"
	Label       string    `json:"label"` // "Gemini 5h"
	UsedPercent float64   `json:"used_percent"`
	Percent     float64   `json:"percent"` // what to draw: used or left, as the user chose
	Caption     string    `json:"caption"` // "62% left"
	ResetAt     time.Time `json:"reset_at,omitempty"`
	ResetIn     string    `json:"reset_in,omitempty"`
	Window      string    `json:"window,omitempty"` // "5h", "7d", "30d"
	Tone        Tone      `json:"tone"`
}

// Reset is an upcoming reset, of a gauge or of a limit that has none.
type Reset struct {
	Label  string    `json:"label"` // "5h", or the title without a known window
	Title  string    `json:"title"`
	In     string    `json:"in"` // "1h 58m"
	At     time.Time `json:"at"`
	Urgent bool      `json:"urgent,omitempty"` // under an hour away
}

// Accounts builds the accounts that aren't hidden, grouped by provider, both
// in the order the user chose.
func Accounts(cfg config.Config, snaps []core.UsageSnapshot) []Account {
	out := AllAccounts(cfg, snaps)
	return slices.DeleteFunc(out, func(a Account) bool { return cfg.Hidden(a.AccountID) })
}

// AllAccounts builds every account, hidden or not, in the user's order.
func AllAccounts(cfg config.Config, snaps []core.UsageSnapshot) []Account {
	out := []Account{} // "[]" in JSON, not null
	for _, snap := range snaps {
		out = append(out, Build(cfg, snap))
	}
	var order []string
	for _, p := range cfg.Dashboard.Providers {
		order = append(order, p.AccountID)
	}
	SortBy(out, order, func(a Account) string { return a.AccountID })
	SortBy(out, cfg.Dashboard.ProviderOrder, func(a Account) string { return a.ProviderID })
	return out
}

// ShortLabel returns a compact label for plain-text lists.
func (g Gauge) ShortLabel() string {
	t := strings.TrimSpace(strings.TrimSuffix(g.Title, " Usage"))
	if g.Window != "" && (t == "" || t == "Usage" || t == "Quota") {
		return g.Window
	}
	if t != "" && g.Window != "" {
		return t + " " + g.Window
	}
	return g.Label
}

// SortBy sorts items by the place of their key in order. Keys that aren't in
// it follow, grouped, as they come.
func SortBy[T any](items []T, order []string, key func(T) string) {
	order = slices.Clone(order)
	for _, item := range items {
		if !slices.Contains(order, key(item)) {
			order = append(order, key(item))
		}
	}
	slices.SortStableFunc(items, func(a, b T) int {
		return cmp.Compare(slices.Index(order, key(a)), slices.Index(order, key(b)))
	})
}

// Filter keeps the accounts whose ID, provider or badge contains query.
func Filter(accounts []Account, query string) []Account {
	query = strings.ToLower(strings.TrimSpace(query))
	return slices.DeleteFunc(slices.Clone(accounts), func(a Account) bool {
		return !strings.Contains(strings.ToLower(a.AccountID+" "+a.ProviderID+" "+a.ProviderName+" "+a.Badge), query)
	})
}

// Build describes one account, hidden or not.
func Build(cfg config.Config, snap core.UsageSnapshot) Account {
	provider, _ := providers.Get(snap.ProviderID)
	a := Account{
		Key:        snap.ProviderID + ":" + snap.AccountID,
		ProviderID: snap.ProviderID, ProviderName: provider.Name, AccountID: snap.AccountID,
		Status: snap.Status, UpdatedAt: snap.Timestamp,
	}
	if plan := cmp.Or(snap.Attributes["plan_tier"], snap.Attributes["plan_type"]); plan != "" {
		a.Plan = strings.ToUpper(plan[:1]) + plan[1:]
	}
	addReset := func(key, title string) {
		at, ok := snap.Resets[key]
		// One reset often comes under several keys.
		if ok && !slices.ContainsFunc(a.Resets, func(r Reset) bool { return r.At.Unix()/60 == at.Unix()/60 }) {
			in, label := time.Until(at), cmp.Or(period(snap.Metrics[key]), title)
			a.Resets = append(a.Resets, Reset{Label: label, Title: title, In: FormatDuration(in), At: at, Urgent: in < time.Hour})
		}
	}
	worst := Gauge{Tone: ToneOK} // the one with the least left
	for _, quota := range provider.Quotas {
		key, title := quota[0], quota[1]
		met, ok := snap.Metrics[key]
		if !ok {
			continue
		}
		g := Gauge{Key: key, Title: title, Window: period(met), UsedPercent: met.Used, ResetAt: snap.Resets[key], Tone: ToneOK}
		g.Label = strings.TrimSpace(title + " " + g.Window)
		g.Percent, g.Caption = met.Left(), formatPercent(met.Left())+" left"
		if cfg.Dashboard.UsageMode == config.UsageModeUsed {
			g.Percent, g.Caption = met.Used, formatPercent(met.Used)+" used"
		}
		if !g.ResetAt.IsZero() {
			g.ResetIn = FormatDuration(time.Until(g.ResetAt))
		}
		if met.Left() <= cfg.UI.CritThreshold*100 {
			g.Tone = ToneCrit
		} else if met.Left() <= cfg.UI.WarnThreshold*100 {
			g.Tone = ToneWarn
		}
		if len(a.Gauges) == 0 || g.UsedPercent > worst.UsedPercent {
			worst = g
		}
		a.Gauges = append(a.Gauges, g)
		addReset(key, g.Label)
	}
	for _, key := range slices.Sorted(maps.Keys(snap.Resets)) {
		addReset(key, strings.ReplaceAll(key, "_", " "))
	}
	slices.SortStableFunc(a.Resets, func(x, y Reset) int { return x.At.Compare(y.At) })

	// A failed poll or two is no reason to call the numbers stale.
	if age := time.Since(snap.Timestamp); snap.Stale && age >= 5*time.Minute {
		a.StaleFor = FormatDuration(age)
	}
	a.Badge, a.Tone = badge(a, worst)
	a.Error = errorLine(a, worst, snap.Message)
	return a
}

func badge(a Account, worst Gauge) (string, Tone) {
	switch {
	case a.Status == core.StatusAuth:
		return "SIGN IN", ToneWarn
	case a.Status == core.StatusError:
		return "ERROR", ToneCrit
	case a.StaleFor != "":
		return "STALE " + a.StaleFor, ToneWarn
	case a.Status == core.StatusLimited && worst.UsedPercent >= 99.5:
		return strings.ToUpper(worst.Label) + " LIMIT", ToneCrit
	case a.Status == core.StatusLimited:
		return "LIMIT", ToneCrit
	case a.Status == core.StatusNearLimit, a.Status == core.StatusOK && worst.Tone != ToneOK:
		return "LOW", ToneWarn
	case a.Status == core.StatusOK:
		return "OK", ToneOK
	}
	return "…", ToneDim
}

func errorLine(a Account, worst Gauge, message string) string {
	message = strings.Join(strings.Fields(message), " ")
	switch {
	case a.StaleFor != "":
		message = strings.TrimSuffix("Quota numbers are "+a.StaleFor+" old · "+message, " · ")
	case a.Status == core.StatusLimited && worst.UsedPercent >= 100: // the empty bar says it
		return ""
	case a.Status != core.StatusAuth && a.Status != core.StatusError && a.Status != core.StatusLimited:
		return ""
	}
	return ansi.Truncate(message, 160, "…")
}

var periodRe = regexp.MustCompile(`^\d+[mhd]`)

// period is the short name of a quota's window, or "" when it isn't known.
func period(met core.Metric) string {
	if met.Window == "monthly" {
		return "30d"
	}
	return periodRe.FindString(met.Window)
}

func formatPercent(p float64) string {
	if p >= 10 {
		p = math.Round(p)
	}
	return strings.TrimSuffix(strconv.FormatFloat(p, 'f', 1, 64), ".0") + "%"
}

// FormatDuration gives the two largest units, down to minutes: 9d 4h, 1h 4m.
func FormatDuration(d time.Duration) string {
	days, hours, minutes := int(d.Hours())/24, int(d.Hours())%24, int(d.Minutes())%60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, minutes)
	case minutes > 0:
		return fmt.Sprintf("%dm", minutes)
	}
	return "<1m"
}

// UpdatedAgo is the age of the numbers, "10 seconds ago", or "" without any.
func (a Account) UpdatedAgo() string {
	if a.UpdatedAt.IsZero() {
		return ""
	}
	age := max(0, time.Since(a.UpdatedAt))
	n, unit := int(age.Seconds()), "second"
	switch {
	case age >= 24*time.Hour:
		n, unit = int(age.Hours())/24, "day"
	case age >= time.Hour:
		n, unit = int(age.Hours()), "hour"
	case age >= time.Minute:
		n, unit = int(age.Minutes()), "minute"
	}
	if n != 1 {
		unit += "s"
	}
	return fmt.Sprintf("%d %s ago", n, unit)
}
