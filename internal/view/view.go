// Package view turns provider usage snapshots into display-ready panels.
//
// It is the single place that decides what an account panel shows: quota
// gauges, resets, the plan and a short error. The terminal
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
