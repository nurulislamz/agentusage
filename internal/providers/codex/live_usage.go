package codex

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

func (p *Provider) fetchLiveUsage(ctx context.Context, acct core.AccountConfig, configDir string, snap *core.UsageSnapshot) (bool, error) {
	auth, _ := readAuth(acct, configDir)
	if strings.TrimSpace(auth.Tokens.AccessToken) == "" {
		return false, nil
	}
	headers := map[string]string{"Accept": "application/json", "User-Agent": "codex-cli"}
	if id := core.FirstNonEmpty(auth.Tokens.AccountID, auth.AccountID, acct.Hint("account_id", "")); id != "" {
		headers["ChatGPT-Account-Id"] = id
	}

	var payload usagePayload
	_, err := shared.Request(ctx, p.Client(), http.MethodGet, usageURLForBase(resolveChatGPTBaseURL(acct, configDir)),
		auth.Tokens.AccessToken, headers, nil, &payload)
	var httpErr *shared.HTTPError
	if errors.As(err, &httpErr) {
		if httpErr.Unauthorized() {
			return false, fmt.Errorf("%w: %w", errLiveUsageAuth, err)
		}
		return false, fmt.Errorf("codex: live usage %w: %s", err, shared.Truncate(strings.TrimSpace(httpErr.Body), maxHTTPErrorBodySize))
	}
	if err != nil {
		return false, fmt.Errorf("codex: live usage: %w", err)
	}

	if applyUsagePayload(&payload, snap) > 0 {
		snap.Raw["rate_limit_source"] = "live"
	} else {
		// Session numbers must not outlive a live answer without windows.
		isRateLimit := func(key string) bool { return strings.HasPrefix(key, "rate_limit_") }
		maps.DeleteFunc(snap.Metrics, func(key string, _ core.Metric) bool { return isRateLimit(key) })
		maps.DeleteFunc(snap.Resets, func(key string, _ time.Time) bool { return isRateLimit(key) })
		snap.Raw["rate_limit_source"] = "live_unavailable"
		snap.Raw["rate_limit_warning"] = "live usage payload did not include limit windows"
	}
	snap.Raw["quota_api"] = "live"
	return true, nil
}

// applyUsagePayload returns how many limit windows it recorded.
func applyUsagePayload(payload *usagePayload, snap *core.UsageSnapshot) int {
	limits := []*usageLimits{&payload.usageLimits}
	nested := cmp.Or(payload.RateLimitStatus, &usageLimits{})
	limits = append(limits, nested)
	shared.SetNonEmpty(snap.Raw, map[string]string{
		"account_email": payload.Email,
		"account_id":    payload.AccountID,
		"plan_type":     cmp.Or(payload.PlanType, nested.PlanType),
	})
	applied := 0
	for _, l := range limits {
		applied += applyUsageLimitDetails(l.RateLimit, "rate_limit", snap)
		applied += applyUsageLimitDetails(l.CodeReviewRateLimit, "rate_limit_code_review", snap)
		for _, extra := range l.AdditionalRateLimits {
			id := cmp.Or(shared.SanitizeMetricName(core.FirstNonEmpty(extra.MeteredFeature, extra.LimitName)), "unknown")
			if id == "codex" {
				continue
			}
			applied += applyUsageLimitDetails(extra.RateLimit, "rate_limit_"+id, snap)
			shared.SetNonEmpty(snap.Raw, map[string]string{"rate_limit_" + id + "_name": extra.LimitName})
		}
		applyCreditLimitDetails(cmp.Or(l.IndividualLimitV2, l.IndividualLimit), snap, "live")
	}
	applyUsageCredits(cmp.Or(payload.Credits, nested.Credits), snap)
	return applied
}

func applyUsageCredits(credits *usageCredits, snap *core.UsageSnapshot) {
	switch {
	case credits == nil:
	case credits.Unlimited:
		snap.Raw["credits"] = "unlimited"
	case credits.HasCredits || credits.HasCreditsV2:
		snap.Raw["credits"] = "available"
		if balance, ok := parseNumber(credits.Balance); ok {
			snap.Raw["credit_balance"] = fmt.Sprintf("$%.2f", balance)
		}
	default:
		snap.Raw["credits"] = "none"
	}
}

// applyUsageLimitDetails records both windows as <prefix>_primary and
// <prefix>_secondary, returning how many there were.
func applyUsageLimitDetails(details *usageLimitDetails, prefix string, snap *core.UsageSnapshot) int {
	if details == nil {
		return 0
	}
	applied := 0
	for key, window := range map[string]*usageWindowInfo{
		prefix + "_primary":   cmp.Or(details.PrimaryWindow, details.Primary),
		prefix + "_secondary": cmp.Or(details.SecondaryWindow, details.Secondary),
	} {
		if window.apply(snap, key) {
			applied++
		}
	}
	return applied
}

func (w *usageWindowInfo) apply(snap *core.UsageSnapshot, key string) bool {
	var remaining float64
	switch {
	case w == nil:
		return false
	case w.UsedPercent != nil:
		remaining = 100 - *w.UsedPercent
	case w.RemainingPercent != nil:
		remaining = *w.RemainingPercent
	default:
		return false
	}
	minutes := cmp.Or((max(w.LimitWindowSeconds, 0)+59)/60, w.WindowMinutes)
	snap.Metrics[key] = shared.Percent(min(max(remaining, 0), 100), formatWindow(minutes))
	if at := cmp.Or(w.ResetAt, w.ResetsAt); at > 0 {
		snap.Resets[key] = time.Unix(at, 0)
	} else if w.ResetAfterSeconds > 0 {
		snap.Resets[key] = time.Now().Add(time.Duration(w.ResetAfterSeconds) * time.Second).Truncate(time.Second)
	}
	return true
}

var chatGPTBaseURLRe = regexp.MustCompile(`(?m)^\s*chatgpt_base_url\s*=\s*["']?([^"'\s#]+)`)

// resolveChatGPTBaseURL prefers the account's URL, then the detected one,
// then config.toml's.
func resolveChatGPTBaseURL(acct core.AccountConfig, configDir string) string {
	fromConfig := ""
	if data, err := os.ReadFile(filepath.Join(configDir, "config.toml")); err == nil {
		if m := chatGPTBaseURLRe.FindSubmatch(data); m != nil {
			fromConfig = string(m[1])
		}
	}
	url := strings.TrimRight(core.FirstNonEmpty(acct.BaseURL, acct.Hint("chatgpt_base_url", ""), fromConfig, defaultChatGPTBaseURL), "/")
	if (strings.HasPrefix(url, "https://chatgpt.com") || strings.HasPrefix(url, "https://chat.openai.com")) &&
		!strings.Contains(url, "/backend-api") {
		url += "/backend-api"
	}
	return url
}

func usageURLForBase(baseURL string) string {
	if strings.Contains(baseURL, "/backend-api") {
		return baseURL + "/wham/usage"
	}
	return baseURL + "/api/codex/usage"
}

type codexCLIRateLimitsSnapshot struct {
	Credits           *usageCredits       `json:"credits,omitempty"`
	IndividualLimit   *creditLimitDetails `json:"individual_limit,omitempty"`
	IndividualLimitV2 *creditLimitDetails `json:"individualLimit,omitempty"`
	PlanType          string              `json:"plan_type,omitempty"`
	PlanTypeV2        string              `json:"planType,omitempty"`
}

type codexCLIRateLimitsResult struct {
	RateLimits            *codexCLIRateLimitsSnapshot           `json:"rate_limits,omitempty"`
	RateLimitsV2          *codexCLIRateLimitsSnapshot           `json:"rateLimits,omitempty"`
	RateLimitsByLimitID   map[string]codexCLIRateLimitsSnapshot `json:"rate_limits_by_limit_id,omitempty"`
	RateLimitsByLimitIDV2 map[string]codexCLIRateLimitsSnapshot `json:"rateLimitsByLimitId,omitempty"`
}

var fetchCodexRateLimitsRPC = fetchCodexRateLimitsRPCProcess

func (p *Provider) fetchCLIRateLimits(ctx context.Context, acct core.AccountConfig, configDir string, snap *core.UsageSnapshot) (bool, error) {
	if _, err := os.Stat(acct.Hint("auth_file", filepath.Join(configDir, "auth.json"))); err != nil {
		return false, nil
	}
	result, err := fetchCodexRateLimitsRPC(ctx, acct, configDir)
	if err != nil {
		return false, err
	}
	return applyCodexCLIRateLimits(result, snap), nil
}

func applyCodexCLIRateLimits(result codexCLIRateLimitsResult, snap *core.UsageSnapshot) bool {
	var candidates []codexCLIRateLimitsSnapshot
	for _, limits := range []*codexCLIRateLimitsSnapshot{result.RateLimitsV2, result.RateLimits} {
		if limits != nil {
			candidates = append(candidates, *limits)
		}
	}
	candidates = slices.AppendSeq(candidates, maps.Values(result.RateLimitsByLimitIDV2))
	candidates = slices.AppendSeq(candidates, maps.Values(result.RateLimitsByLimitID))

	applied, creditLimitApplied := false, false
	for _, c := range candidates {
		if plan := core.FirstNonEmpty(c.PlanTypeV2, c.PlanType); plan != "" {
			snap.Raw["plan_type"] = plan
			applied = true
		}
		applyUsageCredits(c.Credits, snap)
		creditLimitApplied = creditLimitApplied || applyCreditLimitDetails(cmp.Or(c.IndividualLimitV2, c.IndividualLimit), snap, "cli")
		applied = applied || c.Credits != nil || creditLimitApplied
	}
	if applied {
		snap.Raw["quota_api"] = "cli_rpc"
	}
	return applied
}

// fetchCodexRateLimitsRPCProcess asks a short-lived `codex app-server` for
// the account's rate limits over its line-delimited JSON-RPC.
func fetchCodexRateLimitsRPCProcess(ctx context.Context, acct core.AccountConfig, configDir string) (result codexCLIRateLimitsResult, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("codex: app-server rate limits: %w", err)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, core.FirstNonEmpty(acct.Binary, acct.Hint("codex_binary", ""), "codex"), "-s", "read-only", "-a", "never", "app-server")
	cmd.Env = append(os.Environ(), "CODEX_HOME="+configDir)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return result, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return result, err
	}
	if err := cmd.Start(); err != nil {
		return result, err
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 4*1024), 512*1024)
	// await skips notifications until the response with the given id.
	await := func(id string, out any) error {
		for scanner.Scan() {
			var msg struct{ ID, Result, Error json.RawMessage }
			if json.Unmarshal(scanner.Bytes(), &msg) != nil || string(msg.ID) != id {
				continue
			}
			if len(msg.Error) > 0 && string(msg.Error) != "null" {
				return errors.New(string(msg.Error))
			}
			return json.Unmarshal(msg.Result, out)
		}
		return cmp.Or(ctx.Err(), scanner.Err(), fmt.Errorf("no response for request %s", id))
	}

	if _, err := io.WriteString(stdin, `{"id":1,"method":"initialize","params":{"clientInfo":{"name":"agentusage","version":"dev"}}}`+"\n"); err != nil {
		return result, err
	}
	var initialized json.RawMessage
	if err := await("1", &initialized); err != nil {
		return result, fmt.Errorf("initialize: %w", err)
	}
	if _, err := io.WriteString(stdin, `{"method":"initialized","params":{}}`+"\n"+`{"id":2,"method":"account/rateLimits/read","params":{}}`+"\n"); err != nil {
		return result, err
	}
	err = await("2", &result)
	return result, err
}
