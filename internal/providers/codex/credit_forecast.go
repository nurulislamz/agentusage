package codex

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

// creditLimitDetails is the shape returned by the Codex app-server
// individualLimit object. The CLI has returned both numeric JSON values and
// numeric strings across versions, so these fields intentionally stay flexible.
type creditLimitDetails struct {
	Limit              any `json:"limit,omitempty"`
	Used               any `json:"used,omitempty"`
	RemainingPercent   any `json:"remaining_percent,omitempty"`
	RemainingPercentV2 any `json:"remainingPercent,omitempty"`
	ResetsAt           any `json:"resets_at,omitempty"`
	ResetsAtV2         any `json:"resetsAt,omitempty"`
}

type creditUsageObservation struct {
	at    time.Time
	used  float64
	limit float64
}

func applyCreditLimitDetails(details *creditLimitDetails, snap *core.UsageSnapshot, source string) bool {
	if details == nil {
		return false
	}
	limit, ok := parseNumber(details.Limit)
	if !ok || limit <= 0 {
		return false
	}
	used, ok := parseNumber(details.Used)
	if !ok {
		remaining, ok := parseNumber(details.RemainingPercent)
		if !ok {
			if remaining, ok = parseNumber(details.RemainingPercentV2); !ok {
				return false
			}
		}
		used = limit * (100 - remaining) / 100
	}
	used = min(max(used, 0), limit)
	remaining := limit - used
	snap.EnsureMaps()
	snap.Metrics["codex_credit_limit"] = core.Metric{Limit: &limit, Used: &used, Remaining: &remaining, Unit: "credits", Window: "current-period"}
	snap.Metrics["codex_credit_percent_used"] = shared.Percent(100-used/limit*100, "current-period")

	resetAt, ok := parseNumber(details.ResetsAt)
	if !ok {
		resetAt, _ = parseNumber(details.ResetsAtV2)
	}
	if resetAt > 0 {
		snap.Resets["codex_credit_limit"] = time.Unix(int64(resetAt), 0)
	}
	snap.Raw["credit_limit_source"] = source
	return true
}

// applyCreditForecast estimates the credit burn rate. Codex reports the next
// monthly reset but not the period start, so the rate is averaged from the
// inferred start when there is a reset, and otherwise from what this process
// has observed over the last six hours.
func (p *Provider) applyCreditForecast(snap *core.UsageSnapshot, accountID string) {
	metric, ok := snap.Metrics["codex_credit_limit"]
	if !ok || *metric.Limit <= 0 {
		return
	}
	limit, used, now := *metric.Limit, *metric.Used, snap.Timestamp

	if start, ok := inferCreditPeriodStart(snap.Resets["codex_credit_limit"], now); ok && used > 0 && now.Sub(start) > time.Minute {
		applyForecast(snap, used/now.Sub(start).Hours(), limit-used, "current-period average")
		snap.Raw["credit_forecast_source"] = "inferred_period_start"
		snap.Raw["credit_forecast_period_start"] = start.UTC().Format(time.RFC3339)
		return
	}

	p.creditHistoryMu.Lock()
	defer p.creditHistoryMu.Unlock()
	key := cmp.Or(accountID, snap.AccountID)
	history := p.creditHistory[key]
	if n := len(history); n > 0 && (history[n-1].limit != limit || used < history[n-1].used) {
		history = nil // a new period or plan
	}
	history = slices.DeleteFunc(append(history, creditUsageObservation{at: now, used: used, limit: limit}),
		func(o creditUsageObservation) bool { return o.at.Before(now.Add(-6 * time.Hour)) })
	history = history[max(len(history)-12, 0):]
	p.creditHistory[key] = history

	first := history[0]
	if elapsed := now.Sub(first.at); elapsed > time.Minute && used > first.used {
		applyForecast(snap, (used-first.used)/elapsed.Hours(), limit-used, "observed")
		snap.Raw["credit_forecast_source"] = "observed_usage"
		snap.Raw["credit_forecast_observation_start"] = first.at.UTC().Format(time.RFC3339)
	}
}

// inferCreditPeriodStart is one calendar month before the next reset, if that
// reset lies ahead and the period has begun.
func inferCreditPeriodStart(resetAt, observedAt time.Time) (time.Time, bool) {
	start := resetAt.UTC().AddDate(0, -1, 0)
	return start, resetAt.After(observedAt) && start.Before(observedAt)
}

func applyForecast(snap *core.UsageSnapshot, rate, remaining float64, window string) {
	runout := max(remaining, 0) / rate
	snap.Metrics["codex_credit_burn_rate"] = shared.Used(rate, "credits/hour", window)
	snap.Metrics["codex_credit_runout_hours"] = shared.Used(runout, "h", "at current rate")
	snap.Raw["credit_forecast_summary"] = fmt.Sprintf("%.2f credits/hour; %.2f hours remaining", rate, runout)
}
