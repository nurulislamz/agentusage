package view

import (
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers"
)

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
