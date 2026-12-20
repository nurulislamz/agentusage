// Package view turns provider usage snapshots into display-ready panels.
//
// It is the single place that decides what an account panel shows: quota
// gauges, breakdown tables, a daily trend and diagnostic info. The terminal
// dashboard (internal/tui) and the web dashboard (internal/webserve) both
// render these structs, so the two always show the same information.
package view

import (
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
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
	Message      string      `json:"message,omitempty"`
	Summary      string      `json:"summary,omitempty"`
	UpdatedAt    time.Time   `json:"updated_at"`
	// StaleFor is the age of the quota numbers ("3h 20m") when the provider is
	// reusing saved ones because live fetches fail; empty when they're live.
	StaleFor string `json:"stale_for,omitempty"`

	Gauges   []Gauge   `json:"gauges,omitempty"`
	Sections []Section `json:"sections,omitempty"`
	Trend    *Trend    `json:"trend,omitempty"`
	// Resets lists every upcoming reset (quota windows and billing cycles),
	// soonest first.
	Resets []Reset `json:"resets,omitempty"`
	// Info holds raw attributes and diagnostics, shown collapsed.
	Info []Row `json:"info,omitempty"`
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

// NextReset returns the soonest upcoming reset, or nil.
func (a Account) NextReset() *Reset {
	if len(a.Resets) == 0 {
		return nil
	}
	return &a.Resets[0]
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

// Section is a titled table, such as "Models" or "Spending".
type Section struct {
	Title string `json:"title"`
	Rows  []Row  `json:"rows"`
}

// Row is one table line. Share (0–1) draws a proportion bar when set.
type Row struct {
	Label string  `json:"label"`
	Value string  `json:"value"`
	Note  string  `json:"note,omitempty"`
	Share float64 `json:"share,omitempty"`
	Tone  Tone    `json:"tone,omitempty"`
}

// Trend is a daily series drawn as a sparkline.
type Trend struct {
	Label  string           `json:"label"`
	Total  string           `json:"total"`
	Points []core.TimePoint `json:"points"`
}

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
