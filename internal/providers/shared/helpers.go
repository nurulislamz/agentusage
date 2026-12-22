package shared

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	neturl "net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

// ApplyStatusFromResponse sets snap.Status and snap.Message based on the HTTP
// status code. Centralises the 401/403 → StatusAuth, 429 → StatusLimited
// mapping that providers with custom response handling (mistral, gemini_api,
// alibaba_cloud, moonshot, zai) used to hand-roll. Call this first, then add
// provider-specific cases on top if needed. Reads Retry-After when present.
func ApplyStatusFromResponse(resp *http.Response, snap *core.UsageSnapshot) {
	ApplyStatusFromCode(resp.StatusCode, snap, "")
	if snap.Status == core.StatusLimited {
		if retryAfter := resp.Header.Get("Retry-After"); retryAfter != "" {
			snap.Raw["retry_after"] = retryAfter
		}
	}
}

// ApplyStatusFromCode is the response-less variant for callers that only have
// the status code (e.g. shared.FetchJSON returns an error + status code).
// The keyHint is included in the auth-failure message — pass the env-var name
// the user should check (e.g. "MOONSHOT_API_KEY"). Empty means "API key".
func ApplyStatusFromCode(statusCode int, snap *core.UsageSnapshot, keyHint string) {
	switch statusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		hint := "API key"
		if keyHint != "" {
			hint = keyHint
		}
		snap.Status = core.StatusAuth
		snap.Message = fmt.Sprintf("HTTP %d – check %s", statusCode, hint)
	case http.StatusTooManyRequests:
		snap.Status = core.StatusLimited
		snap.Message = "rate limited (HTTP 429)"
	}
}

func ApplyStandardRateLimits(resp *http.Response, snap *core.UsageSnapshot) {
	ApplyRateLimitGroup(resp.Header, snap, "rpm", "requests", "1m",
		"x-ratelimit-limit-requests", "x-ratelimit-remaining-requests", "x-ratelimit-reset-requests")
	ApplyRateLimitGroup(resp.Header, snap, "tpm", "tokens", "1m",
		"x-ratelimit-limit-tokens", "x-ratelimit-remaining-tokens", "x-ratelimit-reset-tokens")
}

func FinalizeStatus(snap *core.UsageSnapshot) {
	if snap.Status == "" {
		snap.Status = core.StatusOK
		snap.Message = "OK"
	}
}

func RequireAPIKey(acct core.AccountConfig, providerID string) (string, *core.UsageSnapshot) {
	apiKey := acct.ResolveAPIKey()
	if apiKey != "" {
		return apiKey, nil
	}
	snap := core.NewAuthSnapshot(providerID, acct.ID,
		fmt.Sprintf("no API key (set %s or configure token)", acct.APIKeyEnv))
	return "", &snap
}

func ResolveBaseURL(acct core.AccountConfig, defaultURL string) string {
	if acct.BaseURL != "" {
		return acct.BaseURL
	}
	return defaultURL
}

const maxResponseBytes = 8 << 20

// HTTPError is a non-200 response.
type HTTPError struct {
	StatusCode int
	Header     http.Header
	Body       string
}

func (e *HTTPError) Error() string { return fmt.Sprintf("HTTP %d", e.StatusCode) }

// Unauthorized reports a 401 or 403.
func (e *HTTPError) Unauthorized() bool {
	return e.StatusCode == http.StatusUnauthorized || e.StatusCode == http.StatusForbidden
}

// Request sends one HTTP request and decodes a 200 JSON response into out
// (skipped when out is nil; a *[]byte receives the raw body). url.Values bodies are sent as a form and other
// non-nil bodies as JSON; a non-empty token becomes the Bearer header. A
// non-200 response is an *HTTPError. A nil client gets a 30-second timeout.
// The response headers are returned whenever a response arrived.
func Request(ctx context.Context, client *http.Client, method, url, token string, headers map[string]string, body, out any) (http.Header, error) {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	var payload io.Reader
	contentType := ""
	switch b := body.(type) {
	case nil:
	case neturl.Values:
		payload, contentType = strings.NewReader(b.Encode()), "application/x-www-form-urlencoded"
	default:
		data, err := json.Marshal(b)
		if err != nil {
			return nil, fmt.Errorf("encoding request: %w", err)
		}
		payload, contentType = bytes.NewReader(data), "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, method, url, payload)
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if resp.StatusCode != http.StatusOK {
		return resp.Header, &HTTPError{StatusCode: resp.StatusCode, Header: resp.Header, Body: string(data)}
	}
	if err != nil {
		return resp.Header, fmt.Errorf("reading body: %w", err)
	}
	if raw, ok := out.(*[]byte); ok {
		*raw = data
	} else if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.Header, fmt.Errorf("parsing response: %w", err)
		}
	}
	return resp.Header, nil
}

// FetchJSON is an authenticated GET that also reports the HTTP status code
// (0 when no response arrived).
func FetchJSON(ctx context.Context, url, apiKey string, out any, client *http.Client) (int, http.Header, error) {
	header, err := Request(ctx, client, http.MethodGet, url, apiKey, nil, nil, out)
	var httpErr *HTTPError
	switch {
	case errors.As(err, &httpErr):
		return httpErr.StatusCode, header, err
	case header == nil:
		return 0, nil, err
	}
	return http.StatusOK, header, err
}

// ProbeRateLimits GETs url, copies redacted headers to snap.Raw, maps 401/403
// and 429 onto the status, and parses the standard RPM/TPM headers.
func ProbeRateLimits(ctx context.Context, url, apiKey string, snap *core.UsageSnapshot, client *http.Client) error {
	status, header, err := FetchJSON(ctx, url, apiKey, nil, client)
	if status == 0 {
		return err
	}
	maps.Copy(snap.Raw, RedactHeaders(header))
	resp := &http.Response{StatusCode: status, Header: header}
	ApplyStatusFromResponse(resp, snap)
	if snap.Status != core.StatusAuth {
		ApplyStandardRateLimits(resp, snap)
	}
	return nil
}

// NearLimitFraction is the remaining share below which a quota is near its limit.
const NearLimitFraction = 0.15

// FractionStatus maps a remaining share (0-1) onto a status.
func FractionStatus(remaining float64) core.Status {
	switch {
	case remaining <= 0:
		return core.StatusLimited
	case remaining < NearLimitFraction:
		return core.StatusNearLimit
	}
	return core.StatusOK
}

// Percent is a 0-100 "%" gauge with the given percentage remaining.
func Percent(remaining float64, window string) core.Metric {
	used, limit := 100-remaining, 100.0
	return core.Metric{Limit: &limit, Used: &used, Remaining: &remaining, Unit: "%", Window: window}
}

// Used is a metric that only counts up.
func Used(v float64, unit, window string) core.Metric {
	return core.Metric{Used: &v, Unit: unit, Window: window}
}

// Gauge is a used amount against a limit.
func Gauge(used, limit float64, unit, window string) core.Metric {
	return core.Metric{Used: &used, Limit: &limit, Unit: unit, Window: window}
}

// SetReset records a reset under key and key+"_reset", unless it is zero.
func SetReset(snap *core.UsageSnapshot, key string, at time.Time) {
	if !at.IsZero() {
		snap.Resets[key], snap.Resets[key+"_reset"] = at, at
	}
}

// Quota is one named quota bucket of a CLI status-line document.
type Quota struct {
	RemainingFraction *float64 `json:"remaining_fraction"`
	ResetTime         string   `json:"reset_time,omitempty"`
	ResetInSeconds    *int64   `json:"reset_in_seconds,omitempty"`
	Disabled          bool     `json:"disabled,omitempty"`
}

// UnmarshalJSON accepts the documented object form and a bare fraction.
func (q *Quota) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) > 0 && data[0] != '{' {
		return json.Unmarshal(data, &q.RemainingFraction)
	}
	type plain Quota
	return json.Unmarshal(data, (*plain)(q))
}

// ResetAt is the bucket's next reset, or zero when unknown.
func (q Quota) ResetAt(receivedAt time.Time) time.Time {
	if t, err := time.Parse(time.RFC3339, strings.TrimSpace(q.ResetTime)); err == nil {
		return t.UTC()
	}
	if q.ResetInSeconds != nil && *q.ResetInSeconds > 0 {
		return receivedAt.Add(time.Duration(*q.ResetInSeconds) * time.Second)
	}
	return time.Time{}
}

// WorstQuota is the lowest remaining share among enabled buckets whose name
// contains one of the keywords (any bucket when none are given).
func WorstQuota(quotas map[string]Quota, keywords ...string) (worst float64, found bool) {
	worst = 1
	for name, q := range quotas {
		if q.RemainingFraction == nil || q.Disabled || (len(keywords) > 0 && !ContainsAny(SanitizeMetricName(name), keywords...)) {
			continue
		}
		worst, found = min(worst, max(*q.RemainingFraction, 0)), true
	}
	return worst, found
}

// ApplyQuota records a bucket as quota_<name> with its reset and returns the
// share remaining. A reset already in the past means the window has rolled
// over: the quota is full again and the reset moves to the next boundary.
func ApplyQuota(snap *core.UsageSnapshot, name string, q Quota, receivedAt, now time.Time) (key string, remaining float64, ok bool) {
	if q.RemainingFraction == nil {
		return "", 0, false
	}
	remaining = min(max(*q.RemainingFraction, 0), 1)
	clean := SanitizeMetricName(name)
	window, period := "quota", time.Duration(0)
	if strings.Contains(clean, "5h") {
		window, period = "5h", 5*time.Hour
	} else if ContainsAny(clean, "weekly", "7d") {
		window, period = "7d", 7*24*time.Hour
	}
	reset := q.ResetAt(receivedAt)
	if !reset.IsZero() && period > 0 && reset.Before(now) {
		for reset.Before(now) {
			reset = reset.Add(period)
		}
		remaining = 1
	}
	key = "quota_" + clean
	snap.Metrics[key] = Percent(remaining*100, window)
	SetReset(snap, key, reset)
	return key, remaining, true
}

// ContainsAny reports whether s contains any of the substrings.
func ContainsAny(s string, subs ...string) bool {
	return slices.ContainsFunc(subs, func(sub string) bool { return strings.Contains(s, sub) })
}

// ConfigDir is the account's config_dir hint, or ~/<name>.
func ConfigDir(acct core.AccountConfig, name string) string {
	if dir := acct.Hint("config_dir", ""); dir != "" {
		return dir
	}
	if home, _ := os.UserHomeDir(); home != "" {
		return filepath.Join(home, name)
	}
	return ""
}

// ReadJSON decodes a JSON file into out and reports whether that worked.
func ReadJSON(path string, out any) bool {
	data, err := os.ReadFile(path)
	return err == nil && json.Unmarshal(data, out) == nil
}

// SetNonEmpty stores each non-empty value in m.
func SetNonEmpty(m map[string]string, values map[string]string) {
	for k, v := range values {
		if v != "" {
			m[k] = v
		}
	}
}

// AnyPathModifiedAfter returns true if any of the given paths, or any file
// beneath a given directory, has an mtime after since. A directory's own mtime
// only changes when direct children are added or removed, so appends to nested
// session logs (the common case) are only visible by walking. Paths that don't
// exist or can't be stat'd are silently skipped.
func AnyPathModifiedAfter(paths []string, since time.Time) bool {
	errFound := errors.New("found")
	for _, path := range paths {
		if path == "" {
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		if info.ModTime().After(since) {
			return true
		}
		if !info.IsDir() {
			continue
		}
		walkErr := filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if fi, err := d.Info(); err == nil && fi.ModTime().After(since) {
				return errFound
			}
			return nil
		})
		if walkErr == errFound {
			return true
		}
	}
	return false
}

// Base centralizes provider metadata and dashboard configuration. Provider
// packages embed it and implement only Fetch.
type Base struct {
	spec       core.ProviderSpec
	HTTPClient *http.Client
}

// NewBase fills spec defaults: ID "unknown", Name from ID, DocsURL from DocURL.
func NewBase(spec core.ProviderSpec) Base {
	if spec.ID == "" {
		spec.ID = "unknown"
	}
	if spec.Info.Name == "" {
		spec.Info.Name = spec.ID
	}
	if spec.Setup.DocsURL == "" {
		spec.Setup.DocsURL = spec.Info.DocURL
	}
	return Base{spec: spec}
}

// Client returns the configured HTTP client, or one with a 30-second timeout.
func (b Base) Client() *http.Client {
	if b.HTTPClient != nil {
		return b.HTTPClient
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (b Base) ID() string                  { return b.spec.ID }
func (b Base) Describe() core.ProviderInfo { return b.spec.Info }
func (b Base) Spec() core.ProviderSpec     { return b.spec }

// DashboardWidget falls back to the default widget when the spec sets none.
func (b Base) DashboardWidget() core.DashboardWidget {
	if b.spec.Dashboard.IsZero() {
		return core.DefaultDashboardWidget()
	}
	return b.spec.Dashboard
}

// Dashboard is the default widget with a provider's gauge order and labels.
func Dashboard(priority []string, labels map[string]string) core.DashboardWidget {
	w := core.DefaultDashboardWidget()
	w.GaugePriority = priority
	maps.Copy(w.MetricLabelOverrides, labels)
	return w
}

// SanitizeMetricName lowercases name and joins its alphanumeric runs with
// single underscores, for use in metric keys.
func SanitizeMetricName(name string) string {
	var b strings.Builder
	lastUnderscore := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastUnderscore = false
		} else if !lastUnderscore && b.Len() > 0 {
			b.WriteByte('_')
			lastUnderscore = true
		}
	}
	return strings.TrimSuffix(b.String(), "_")
}

// ApplyRateLimitGroup records one limit/remaining/reset header triple as the
// metric key (and its reset as key+"_reset") when either count is present.
func ApplyRateLimitGroup(h http.Header, snap *core.UsageSnapshot, key, unit, window, limitH, remainH, resetH string) {
	limit, remaining := parseFloat(h.Get(limitH)), parseFloat(h.Get(remainH))
	if snap == nil || (limit == nil && remaining == nil) {
		return
	}
	snap.EnsureMaps()
	snap.Metrics[key] = core.Metric{Limit: limit, Remaining: remaining, Unit: unit, Window: window}
	if t := parseResetTime(h.Get(resetH)); t != nil {
		snap.Resets[key+"_reset"] = *t
	}
}

func parseFloat(val string) *float64 {
	f, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
	if err != nil {
		return nil
	}
	return &f
}

// parseResetTime accepts a unix timestamp, an RFC 3339 time or a duration
// from now.
func parseResetTime(val string) *time.Time {
	val = strings.TrimSpace(val)
	if ts, err := strconv.ParseFloat(val, 64); err == nil && ts > 1_000_000_000 {
		t := time.Unix(int64(ts), 0)
		return &t
	}
	if t, err := time.Parse(time.RFC3339, val); err == nil {
		return &t
	}
	if d, err := time.ParseDuration(val); err == nil {
		t := time.Now().Add(d)
		return &t
	}
	return nil
}

// RedactHeaders flattens headers, masking credential-bearing ones.
func RedactHeaders(headers http.Header) map[string]string {
	out := make(map[string]string, len(headers))
	for k, vals := range headers {
		val := strings.Join(vals, ", ")
		switch strings.ToLower(k) {
		case "authorization", "x-api-key", "cookie":
			if len(val) > 8 {
				val = val[:4] + "..." + val[len(val)-4:]
			} else {
				val = "****"
			}
		}
		out[k] = val
	}
	return out
}

// Truncate shortens s to maxLen runes, appending "…" if truncated.
func Truncate(s string, maxLen int) string {
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	if maxLen <= 1 {
		return "…"
	}
	return string(runes[:maxLen-1]) + "…"
}

// UsedPercent is a "percent" gauge that carries used and remaining but no
// limit, floored at 0 remaining.
func UsedPercent(used float64, window string) core.Metric {
	remaining := max(100-used, 0)
	return core.Metric{Used: &used, Remaining: &remaining, Unit: "percent", Window: window}
}
