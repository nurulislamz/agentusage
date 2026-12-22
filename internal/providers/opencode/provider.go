package opencode

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

var (
	loadStoredSession  = config.LoadSession
	loadBrowserSession = loadOrRefreshBrowserSession
	newConsoleClient   = NewConsoleClient
)

// OpenCode Zen exposes only OpenAI-compatible chat/messages/models endpoints
// behind its API-key auth (verified via reverse-engineering against the
// upstream source at github.com/anomalyco/opencode). Billing, usage history,
// and key management live behind session-cookie SolidStart RPCs that this
// provider does not (yet) authenticate against — those would need a separate
// cookie-based code path.
//
// As a result, the only signal we get from a poll is "is this key valid?".
// Tile metrics (token spend, model burn, project breakdown, tool usage,
// activity totals) come from the OpenCode telemetry plugin and flow in via
// the telemetry pipeline once an account with provider_id=opencode exists.
const (
	defaultBaseURL = "https://opencode.ai"
	modelsPath     = "/zen/v1/models"
	goUsagePath    = "/zen/go/v1/usage"
)

type goUsageResponse struct {
	Usage map[string]struct {
		Percent  float64 `json:"percent"`
		Status   string  `json:"status"`
		ResetsAt string  `json:"resetsAt"`
	} `json:"usage"`
}

type Provider struct {
	shared.Base
}

func New() *Provider {
	return &Provider{
		Base: shared.NewBase(core.ProviderSpec{
			ID: "opencode",
			Info: core.ProviderInfo{
				Name:         "OpenCode",
				Capabilities: []string{"zen_models_endpoint", "telemetry_driven_metrics", "console_billing", "subscription_usage"},
				DocURL:       "https://opencode.ai/docs/",
			},
			Auth: core.ProviderAuthSpec{
				Type:                core.ProviderAuthTypeAPIKey,
				APIKeyEnv:           "OPENCODE_API_KEY",
				DefaultAccountID:    "opencode",
				SupplementalTypes:   []core.ProviderAuthType{core.ProviderAuthTypeBrowserSession},
				BrowserCookieDomain: ".opencode.ai",
				BrowserCookieName:   "auth",
				BrowserConsoleURL:   "https://opencode.ai/auth",
			},
			Setup: core.ProviderSetupSpec{
				Quickstart: []string{
					"Set OPENCODE_API_KEY (or ZEN_API_KEY) with your OpenCode Zen key for chat-surface auth.",
					"For balance / monthly usage / subscription data: open Settings → 5 KEYS, highlight opencode, and press c to import the session cookie from your browser.",
					"Tile spend / model / activity metrics are populated from the OpenCode telemetry plugin; see Settings → 7 INTEG.",
				},
			},
			Dashboard: shared.Dashboard([]string{"rolling_usage", "weekly_usage", "monthly_usage_pct", "console_balance", "monthly_limit"}, map[string]string{
				"rolling_usage":     "5h Usage",
				"weekly_usage":      "Weekly",
				"monthly_usage_pct": "Monthly",
				"console_balance":   "Balance",
				"monthly_usage":     "Month Spend",
				"monthly_limit":     "Month Limit",
				"reload_amount":     "Reload",
				"reload_trigger":    "Reload At",
			}),
		}),
	}
}

func (p *Provider) Fetch(ctx context.Context, acct core.AccountConfig) (core.UsageSnapshot, error) {
	apiKey, authSnap := shared.RequireAPIKey(acct, p.ID())
	if authSnap != nil && acct.BrowserCookie == nil {
		return *authSnap, nil
	}

	baseURL := shared.ResolveBaseURL(acct, defaultBaseURL)
	snap := core.NewUsageSnapshot(p.ID(), acct.ID)
	snap.SetAttribute("auth_scope", "zen")
	snap.SetAttribute("api_base_url", baseURL)

	if authSnap == nil {
		status, err := p.fetchZen(ctx, baseURL, apiKey, &snap)
		shared.ApplyStatusFromCode(status, &snap, "OPENCODE_API_KEY")
		if err != nil && snap.Status != "" {
			return snap, nil
		}
		// With a browser session the console may still provide the data.
		if err != nil && acct.BrowserCookie == nil {
			return snap, fmt.Errorf("opencode zen models: %w", err)
		}
	}

	// The console adds balance, monthly usage and subscription. Failing to
	// reach it only matters when no API key vouches for the account.
	if err := p.enrichFromConsole(ctx, acct, &snap); err != nil {
		var httpErr *shared.HTTPError
		switch {
		case errors.As(err, &httpErr) && httpErr.Unauthorized():
			snap.SetDiagnostic("opencode_console_auth_error", err.Error())
			snap.Raw["console_auth_status"] = strconv.Itoa(httpErr.StatusCode)
		case !errors.Is(err, errNoCookieConfigured):
			snap.Raw["console_error"] = err.Error()
		}
		if authSnap != nil {
			snap.Status, snap.Message = authSnap.Status, authSnap.Message
		}
	}

	shared.FinalizeStatus(&snap)
	if snap.Status == core.StatusOK || snap.Status == core.StatusLimited {
		snap.Message = statusMessage(&snap)
	}
	return snap, nil
}

// fetchZen validates the API key against the models endpoint, returning its
// HTTP status, and reads the Go plan's usage windows.
func (p *Provider) fetchZen(ctx context.Context, baseURL, apiKey string, snap *core.UsageSnapshot) (int, error) {
	var models struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	status, _, err := shared.FetchJSON(ctx, baseURL+modelsPath, apiKey, &models, p.Client())
	if status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusTooManyRequests {
		return status, err
	}
	var ids []string
	for _, m := range models.Data {
		if id := strings.TrimSpace(m.ID); id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) > 0 {
		snap.SetAttribute("available_models", strings.Join(ids, ", "))
		snap.SetAttribute("available_models_count", strconv.Itoa(len(ids)))
	}

	var goUsage goUsageResponse
	if _, _, usageErr := shared.FetchJSON(ctx, baseURL+goUsagePath, apiKey, &goUsage, p.Client()); usageErr != nil {
		return status, err
	}
	for _, w := range usageWindows {
		usage := goUsage.Usage[w.apiField]
		snap.Metrics[w.metric] = shared.UsedPercent(usage.Percent, w.window)
		if at, err := time.Parse(time.RFC3339, usage.ResetsAt); err == nil {
			snap.Resets[w.metric] = at
			if w.metric == "monthly_usage_pct" {
				snap.Resets["monthly_usage"] = at
			}
		}
		if usage.Status == "rate-limited" || usage.Percent >= 100 {
			snap.Status = core.StatusLimited
		}
	}
	return status, err
}

func statusMessage(snap *core.UsageSnapshot) string {
	// left is the percentage remaining; the console reports only usage.
	left := func(key string) (float64, bool) {
		m, ok := snap.Metrics[key]
		if !ok {
			return 100, false
		}
		return 100 - *m.Used, true
	}
	if balance, ok := snap.Metrics["console_balance"]; ok {
		msg := fmt.Sprintf("$%.2f balance", *balance.Remaining)
		if pct, ok := left("rolling_usage"); ok {
			msg += fmt.Sprintf(" · %.2f%% 5h", pct)
		}
		if pct, ok := left("weekly_usage"); ok {
			msg += fmt.Sprintf(" · %.2f%% weekly", pct)
		}
		return msg
	}
	if _, ok := snap.Metrics["rolling_usage"]; ok {
		worst := 100.0
		for _, w := range usageWindows {
			pct, _ := left(w.metric)
			worst = min(worst, pct)
		}
		return fmt.Sprintf("OpenCode Go · %.2f%% rem", max(worst, 0))
	}
	if count := snap.Attributes["available_models_count"]; count != "" {
		return fmt.Sprintf("OpenCode Go (%s models)", count)
	}
	return "OpenCode Go"
}

var errNoCookieConfigured = errors.New("opencode: no browser session configured")

// consoleSession picks the account's cookie: the stored session, then the
// configured cookie, then whatever the browser has. The stored one is used
// without refreshing, because a refresh would overwrite it when several
// accounts use different browsers for the same domain.
func consoleSession(ctx context.Context, acct core.AccountConfig) (config.BrowserSession, bool) {
	session, ok, err := loadStoredSession(acct.ID)
	if err == nil && ok && session.Value != "" {
		return session, true
	}
	if cookie := strings.TrimSpace(acct.Cookie); cookie != "" {
		return config.BrowserSession{Domain: "opencode.ai", CookieName: "auth", Value: cookie}, true
	}
	if acct.BrowserCookie == nil {
		acct.BrowserCookie = &core.BrowserCookieRef{Domain: "opencode.ai", CookieName: "auth"}
	}
	session, ok, err = loadBrowserSession(ctx, acct, nil)
	return session, err == nil && ok && session.Value != ""
}

// enrichFromConsole merges the console's billing and quota windows into the
// snapshot. It returns errNoCookieConfigured when the user hasn't opted in to
// browser-session auth.
func (p *Provider) enrichFromConsole(ctx context.Context, acct core.AccountConfig, snap *core.UsageSnapshot) error {
	session, ok := consoleSession(ctx, acct)
	if !ok {
		return errNoCookieConfigured
	}
	client := newConsoleClient(session.Value, session.CookieName, strings.TrimSpace(acct.Hint("opencode_workspace_id", "")))
	if client.WorkspaceID == "" {
		id, err := client.DiscoverWorkspaceID(ctx)
		if err != nil {
			snap.SetDiagnostic("opencode_console_workspace_error", err.Error())
			return errNoCookieConfigured
		}
		client.WorkspaceID = id
	}

	windows, billing, pageErr := client.FetchGoUsagePage(ctx)
	if pageErr != nil {
		snap.SetDiagnostic("opencode_page_scrape_error", pageErr.Error())
	}
	if billing.Balance == 0 && billing.MonthlyUsage == 0 && billing.MonthlyLimit == nil {
		rpcBilling, rpcErr := client.QueryBillingInfo(ctx)
		if rpcErr == nil {
			billing = rpcBilling
		} else if pageErr != nil {
			// Neither source worked: report that instead of a $0 balance.
			for _, err := range []error{rpcErr, pageErr} {
				var httpErr *shared.HTTPError
				if errors.As(err, &httpErr) && httpErr.Unauthorized() {
					return err
				}
			}
			return fmt.Errorf("opencode console: billing unavailable (page scrape: %v, fallback: %v)", pageErr, rpcErr)
		}
	}

	balance, usage, reload, trigger := billing.Balance/1e8, billing.MonthlyUsage/1e8, billing.ReloadAmount/1e8, billing.ReloadTrigger/1e8
	snap.Metrics["console_balance"] = core.Metric{Remaining: &balance, Unit: "USD", Window: "current"}
	snap.Metrics["monthly_usage"] = shared.Used(usage, "USD", "month")
	snap.Metrics["reload_amount"] = core.Metric{Limit: &reload, Unit: "USD"}
	snap.Metrics["reload_trigger"] = core.Metric{Limit: &trigger, Unit: "USD"}
	if billing.MonthlyLimit != nil {
		limit := *billing.MonthlyLimit / 1e8
		remaining := limit - usage
		snap.Metrics["monthly_limit"] = core.Metric{Limit: &limit, Used: &usage, Remaining: &remaining, Unit: "USD", Window: "month"}
	}
	if billing.SubscriptionID != nil {
		snap.SetAttribute("subscription_status", "active")
	}
	for _, w := range usageWindows {
		if usage, ok := windows[w.metric]; ok {
			snap.Metrics[w.metric] = shared.Gauge(*usage.UsagePercent, 100, "percent", w.window)
			if usage.ResetInSec > 0 {
				snap.Resets[w.metric+"_reset"] = snap.Timestamp.Add(time.Duration(usage.ResetInSec) * time.Second)
			}
		}
	}
	shared.SetNonEmpty(snap.Attributes, map[string]string{
		"subscription_plan":       billing.SubscriptionPlan,
		"payment_method_last4":    billing.PaymentMethodLast4,
		"payment_method_type":     billing.PaymentMethodType,
		"auth_scope":              "zen+console",
		"console_session_browser": session.SourceBrowser,
	})
	return nil
}
