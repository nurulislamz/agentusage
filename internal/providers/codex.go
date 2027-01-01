package providers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

var codex = core.Provider{
	ID: "codex", Name: "Codex",
	Quotas: [][2]string{
		{"codex_credit_percent_used", "Credits Used %"},
		{"rate_limit_primary", "Quota"},
		{"rate_limit_secondary", "Quota"},
		{"rate_limit_code_review_primary", "Code Review"},
	},
	Fetch: fetchCodex,
}

func fetchCodex(ctx context.Context, acct core.AccountConfig, _ core.UsageSnapshot) (core.UsageSnapshot, error) {
	snap := core.NewUsageSnapshot(acct.Provider, acct.ID)
	var usage object
	accountID := ""
	err := codexApp.call(ctx, acct.ID, func() (string, error) {
		var auth object
		err := readJSON(cmp.Or(acct.AuthFile, filepath.Join(acct.ConfigDir, "auth.json")), &auth)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("reading the Codex sign-in: %w", err)
		}
		tokens := auth.obj("tokens")
		accountID = cmp.Or(tokens.str("account_id"), auth.str("account_id"))
		token := tokens.str("access_token")
		if token == "" {
			return "", signInError("not signed in")
		}
		return token, nil
	}, func(token string) error {
		headers := map[string]string{"Accept": "application/json", "User-Agent": "codex-cli"}
		if id := cmp.Or(accountID, jwtClaims(token).obj("https://api.openai.com/auth").str("chatgpt_account_id")); id != "" {
			headers["ChatGPT-Account-Id"] = id
		}
		return explain(request(ctx, codexUsageURL(acct), token, headers, nil, &usage))
	})
	if needsSignIn(err) {
		snap.Status, snap.Message = core.StatusAuth, signInMessage("Codex", acct.ID)
	}
	if err != nil {
		return snap, err
	}

	// The limits are at the top level, under rate_limit_status, or both.
	for _, limits := range []object{usage, usage.obj("rate_limit_status")} {
		snap.SetAttribute("plan_type", limits.str("plan_type"))
		codexWindows(&snap, "rate_limit", limits.obj("rate_limit"))
		codexWindows(&snap, "rate_limit_code_review", limits.obj("code_review_rate_limit"))
		extras, _ := limits["additional_rate_limits"].([]any)
		for _, extra := range extras {
			extra, _ := extra.(map[string]any)
			name := object(extra).str("metered_feature", "limit_name")
			name = strings.Trim(nonAlphanumeric.ReplaceAllString(strings.ToLower(name), "_"), "_")
			if name != "codex" {
				codexWindows(&snap, "rate_limit_"+cmp.Or(name, "unknown"), object(extra).obj("rate_limit"))
			}
		}
		codexCredits(&snap, limits)
		codexCredits(&snap, limits.obj("spend_control"))
	}

	worst := 0.0
	for _, m := range snap.Metrics {
		worst = max(worst, m.Used/m.Limit*100)
	}
	snap.Status, snap.Message = core.StatusOK, "Codex live usage data"
	if worst >= 100 {
		snap.Status = core.StatusLimited
	} else if worst >= 90 {
		snap.Status = core.StatusNearLimit
	}
	return snap, nil
}

var codexBaseURLRe = regexp.MustCompile(`(?m)^\s*chatgpt_base_url\s*=\s*["']?([^"'\s#]+)`)

// codexUsageURL builds on the account's URL, config.toml's, or the default.
func codexUsageURL(acct core.AccountConfig) string {
	base := acct.BaseURL
	if base == "" {
		data, _ := os.ReadFile(filepath.Join(acct.ConfigDir, "config.toml"))
		if m := codexBaseURLRe.FindSubmatch(data); m != nil {
			base = string(m[1])
		}
	}
	base = strings.TrimRight(cmp.Or(base, "https://chatgpt.com"), "/")
	if base == "https://chatgpt.com" || base == "https://chat.openai.com" {
		base += "/backend-api"
	}
	if strings.Contains(base, "/backend-api") {
		return base + "/wham/usage"
	}
	return base + "/api/codex/usage"
}

// codexWindows records the primary and secondary window of one limit.
func codexWindows(snap *core.UsageSnapshot, key string, limit object) {
	for name, period := range map[string]string{"primary": "5h", "secondary": "7d"} {
		window := limit.obj(name+"_window", name)
		left, ok := window.num("remaining_percent")
		if used, known := window.num("used_percent"); known {
			left, ok = 100-used, true
		}
		if !ok {
			continue
		}
		minutes, _ := window.num("window_minutes")
		if seconds, _ := window.num("limit_window_seconds"); seconds > 0 {
			minutes = math.Ceil(seconds / 60)
		}
		if m := int(minutes); m >= 24*60 && m%(24*60) == 0 {
			period = fmt.Sprintf("%dd", m/(24*60))
		} else if m >= 60 && m%60 == 0 {
			period = fmt.Sprintf("%dh", m/60)
		} else if m > 0 {
			period = fmt.Sprintf("%dm", m)
		}
		reset := window.time("reset_at", "resets_at")
		if after, _ := window.num("reset_after_seconds"); reset.IsZero() && after > 0 {
			reset = time.Now().Add(time.Duration(after) * time.Second).Truncate(time.Second)
		}
		snap.SetQuota(key+"_"+name, period, left, reset)
	}
}

// codexCredits records the credit allowance of business plans, if there is one.
func codexCredits(snap *core.UsageSnapshot, limits object) {
	credits := limits.obj("individual_limit")
	limit, _ := credits.num("limit")
	used, ok := credits.num("used")
	if left, known := credits.num("remaining_percent"); !ok && known {
		used, ok = limit*(100-left)/100, true
	}
	if !ok || limit <= 0 {
		return
	}
	used = min(max(used, 0), limit)
	snap.Metrics["codex_credit_limit"] = core.Metric{Limit: limit, Used: used, Unit: "credits", Window: "current-period"}
	snap.SetQuota("codex_credit_percent_used", "current-period", 100-used/limit*100, credits.time("reset_at", "resets_at"))
}

// agentusage's own sign-in, with the public Codex client ID and the device
// sign-in that `codex login --device-auth` uses.

const codexClientID = "app_EMoamEEZ73f0CkXaXp7hrann"

// Variable so tests can point it at their own server.
var codexAuthURL = "https://auth.openai.com"

var codexApp = oauthApp{
	lead: 5 * time.Minute,
	renew: func(ctx context.Context, refreshToken string) (config.OAuthToken, error) {
		return requestToken(ctx, codexAuthURL+"/oauth/token", nil, url.Values{
			"grant_type":    {"refresh_token"},
			"client_id":     {codexClientID},
			"refresh_token": {refreshToken},
		})
	},
}

func startCodexLogin(ctx context.Context) (WebLogin, error) {
	api := codexAuthURL + "/api/accounts/deviceauth"
	var device object
	if err := request(ctx, api+"/usercode", "", nil, map[string]string{"client_id": codexClientID}, &device); err != nil {
		return WebLogin{}, fmt.Errorf("starting the Codex sign-in: %w", explain(err))
	}
	userCode := device.str("user_code")
	if userCode == "" {
		return WebLogin{}, errors.New("starting the Codex sign-in: no code in the answer")
	}
	seconds, _ := device.num("interval")
	approval := map[string]string{"device_auth_id": device.str("device_auth_id"), "user_code": userCode}
	return WebLogin{
		URL: "https://auth.openai.com/codex/device", Code: userCode,
		wait: func(ctx context.Context) (config.OAuthToken, error) {
			var approved object
			err := pollLogin(ctx, time.Duration(cmp.Or(seconds, 5)*float64(time.Second)), func() error {
				return request(ctx, api+"/token", "", nil, approval, &approved)
			})
			if err != nil {
				return config.OAuthToken{}, err
			}
			return requestToken(ctx, codexAuthURL+"/oauth/token", nil, url.Values{
				"grant_type":    {"authorization_code"},
				"client_id":     {codexClientID},
				"code":          {approved.str("authorization_code")},
				"code_verifier": {approved.str("code_verifier")},
				"redirect_uri":  {"https://auth.openai.com/deviceauth/callback"},
			})
		},
	}, nil
}
