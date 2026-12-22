package command_code

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

const (
	defaultBaseURL   = "https://api.commandcode.ai"
	whoamiPath       = "/alpha/whoami"
	creditsPath      = "/alpha/billing/credits"
	subscriptionPath = "/alpha/billing/subscriptions"
	summaryPath      = "/alpha/usage/summary"
)

// plans lists each plan's monthly credit cap and display name.
var plans = map[string]struct {
	cap  float64
	name string
}{
	"individual-goat":     {70, "GOAT"},
	"individual-go":       {10, "Go"},
	"individual-pro":      {30, "Pro"},
	"individual-pro-v1":   {80, "Pro"},
	"individual-provider": {15, "Provider"},
	"individual-max":      {150, "Max"},
	"individual-ultra":    {300, "Ultra"},
	"teams-pro":           {40, "Teams Pro"},
}

// lookupPlan finds a plan by its ID, or by the longest known ID that prefixes
// it. An unknown plan has no cap and a name derived from its ID.
func lookupPlan(planID string) (monthlyCap float64, name string) {
	id := strings.ToLower(strings.ReplaceAll(planID, "_", "-"))
	best := ""
	for k := range plans {
		if strings.HasPrefix(id, k) && len(k) > len(best) {
			best = k
		}
	}
	if best != "" {
		return plans[best].cap, plans[best].name
	}
	cleaned := strings.TrimPrefix(strings.TrimPrefix(planID, "individual-"), "teams-")
	return 0, strings.ToUpper(strings.ReplaceAll(cleaned, "-", " "))
}

type Provider struct {
	shared.Base
}

func New() *Provider {
	return &Provider{
		Base: shared.NewBase(core.ProviderSpec{
			ID: "command_code",
			Info: core.ProviderInfo{
				Name:         "Command Code",
				Capabilities: []string{"usage_endpoint", "credits_endpoint", "subscription_endpoint"},
				DocURL:       "https://commandcode.ai/docs",
			},
			Auth: core.ProviderAuthSpec{
				Type: core.ProviderAuthTypeAPIKey,
			},
			Dashboard: shared.Dashboard([]string{"five_hour_usage", "weekly_usage", "monthly_subscription", "balance"}, map[string]string{
				"monthly_subscription": "Monthly Subscription",
				"monthly_credits":      "Monthly Credits",
				"five_hour_usage":      "5h Limit",
				"weekly_usage":         "Weekly Limit",
				"balance":              "Balance",
				"total_cost":           "Period Spend",
				"total_tokens":         "Period Tokens",
			}),
		}),
	}
}

type windowLimit struct {
	Used     float64 `json:"used"`
	Cap      float64 `json:"cap"`
	Exceeded bool    `json:"exceeded"`
	ResetAt  int64   `json:"resetAt"`
}

// apply records the window as <name>_usage and reports whether it is used up.
func (w windowLimit) apply(snap *core.UsageSnapshot, name, window string) bool {
	if w.Cap <= 0 {
		return w.Exceeded
	}
	key := name + "_usage"
	snap.Metrics[key] = shared.UsedPercent(w.Used/w.Cap*100, window)
	snap.SetAttribute(name+"_cap", fmt.Sprintf("$%.2f", w.Cap))
	snap.SetAttribute(name+"_used", fmt.Sprintf("$%.2f", w.Used))
	if w.ResetAt > 0 {
		snap.Resets[key] = time.UnixMilli(w.ResetAt)
	}
	return w.Exceeded || w.Used >= w.Cap
}

type creditsResponse struct {
	Credits struct {
		MonthlyCredits   float64 `json:"monthlyCredits"`
		PurchasedCredits float64 `json:"purchasedCredits"`
		FreeCredits      float64 `json:"freeCredits"`
	} `json:"credits"`
	WindowLimits struct {
		Exceeded string      `json:"exceeded"`
		FiveHour windowLimit `json:"fiveHour"`
		Weekly   windowLimit `json:"weekly"`
	} `json:"windowLimits"`
}

type subscriptionResponse struct {
	Success bool `json:"success"`
	Data    struct {
		PlanID             string `json:"planId"`
		Status             string `json:"status"`
		CurrentPeriodStart string `json:"currentPeriodStart"`
		CurrentPeriodEnd   string `json:"currentPeriodEnd"`
	} `json:"data"`
}

type whoamiResponse struct {
	Success bool `json:"success"`
	User    struct {
		Name     string `json:"name"`
		UserName string `json:"userName"`
		Email    string `json:"email"`
	} `json:"user"`
	Org *struct {
		ID string `json:"id"`
	} `json:"org"`
}

type summaryResponse struct {
	TotalCost   float64 `json:"totalCost"`
	TotalTokens int64   `json:"totalTokens"`
}

func (p *Provider) Fetch(ctx context.Context, acct core.AccountConfig) (core.UsageSnapshot, error) {
	apiKey, authSnap := shared.RequireAPIKey(acct, p.ID())
	if authSnap != nil {
		return *authSnap, nil
	}

	baseURL := shared.ResolveBaseURL(acct, defaultBaseURL)
	snap := core.NewUsageSnapshot(p.ID(), acct.ID)
	snap.SetAttribute("api_base_url", baseURL)

	query := url.Values{}
	get := func(path string, out any) error {
		u := baseURL + path
		if len(query) > 0 {
			u += "?" + query.Encode()
		}
		_, err := shared.Request(ctx, p.Client(), http.MethodGet, u, apiKey,
			map[string]string{"User-Agent": "cli", "Content-Type": "application/json"}, nil, out)
		return err
	}

	var who whoamiResponse
	if get(whoamiPath, &who) == nil && who.Success {
		snap.SetAttribute("user_name", who.User.Name)
		snap.SetAttribute("user_email", who.User.Email)
		snap.SetAttribute("user_handle", who.User.UserName)
		if who.Org != nil && who.Org.ID != "" {
			snap.SetAttribute("org_id", who.Org.ID)
			query.Set("orgId", who.Org.ID)
		}
	}

	var creds creditsResponse
	if err := get(creditsPath, &creds); err != nil {
		var httpErr *shared.HTTPError
		if errors.As(err, &httpErr) && httpErr.Unauthorized() {
			shared.ApplyStatusFromCode(httpErr.StatusCode, &snap, "COMMAND_CODE_API_KEY")
			return snap, nil
		}
		return snap, fmt.Errorf("command code credits: %w", err)
	}
	monthly, limits := creds.Credits.MonthlyCredits, creds.WindowLimits
	balance := monthly + creds.Credits.PurchasedCredits + creds.Credits.FreeCredits
	snap.Metrics["balance"] = core.Metric{Remaining: &balance, Unit: "USD"}
	fiveHourExceeded := limits.FiveHour.apply(&snap, "five_hour", "5h") || limits.Exceeded == "fiveHour"
	weeklyExceeded := limits.Weekly.apply(&snap, "weekly", "7d") || limits.Exceeded == "weekly"

	var sub subscriptionResponse
	if get(subscriptionPath, &sub) == nil && sub.Success {
		if sub.Data.PlanID != "" {
			_, name := lookupPlan(sub.Data.PlanID)
			snap.SetAttribute("plan_id", sub.Data.PlanID)
			snap.SetAttribute("plan_name", name)
		}
		snap.SetAttribute("subscription_status", sub.Data.Status)
		snap.SetAttribute("billing_cycle_start", sub.Data.CurrentPeriodStart)
		snap.SetAttribute("billing_cycle_end", sub.Data.CurrentPeriodEnd)
		if end, err := time.Parse(time.RFC3339, sub.Data.CurrentPeriodEnd); err == nil {
			for _, key := range []string{"billing_period", "billing_cycle_end", "monthly_subscription", "monthly_credits"} {
				snap.Resets[key] = end
			}
		}
	}

	if sub.Data.CurrentPeriodStart != "" {
		query.Set("since", sub.Data.CurrentPeriodStart)
	}
	var sum summaryResponse
	if get(summaryPath, &sum) == nil {
		snap.Metrics["total_cost"] = shared.Used(sum.TotalCost, "USD", "billing-period")
		snap.Metrics["total_tokens"] = shared.Used(float64(sum.TotalTokens), "tokens", "billing-period")
	}

	planCap, _ := lookupPlan(sub.Data.PlanID)
	if planCap <= 0 && (monthly > 0 || sum.TotalCost > 0) {
		planCap = monthly + sum.TotalCost
	}
	monthlyExceeded := limits.Exceeded == "monthly" || (monthly <= 0.20 && balance <= 0.20)
	if planCap > 0 {
		used := sum.TotalCost
		if used <= 0 && planCap >= monthly {
			used = planCap - monthly
		}
		pct := shared.UsedPercent(min(max(used/planCap*100, 0), 100), "month")
		pct.Limit = core.Float64Ptr(100)
		snap.Metrics["monthly_subscription"] = pct
		snap.Metrics["monthly_credits"] = core.Metric{Limit: &planCap, Used: &used, Remaining: &monthly, Unit: "USD", Window: "month"}
		snap.SetAttribute("monthly_cap", fmt.Sprintf("$%.2f", planCap))
		snap.SetAttribute("monthly_used", fmt.Sprintf("$%.2f", used))
		snap.SetAttribute("monthly_remaining", fmt.Sprintf("$%.2f", monthly))
		monthlyExceeded = monthlyExceeded || used >= planCap
	}

	label := "Command Code"
	if name := snap.Attributes["plan_name"]; name != "" {
		label += " (" + name + ")"
	}
	snap.Status = core.StatusLimited
	switch weekly := snap.Metrics["weekly_usage"].Remaining; {
	case monthlyExceeded:
		snap.Message = label + " · Monthly Limit Reached"
	case weeklyExceeded:
		snap.Message = label + " · Weekly Limit Reached"
	case fiveHourExceeded:
		snap.Message = label + " · 5h Limit Reached"
	default:
		snap.Status = core.StatusOK
		if weekly != nil {
			snap.Message = fmt.Sprintf("%s · %.1f%% wk rem", label, *weekly)
		} else {
			snap.Message = fmt.Sprintf("%s · $%.2f", label, balance)
		}
	}
	return snap, nil
}
