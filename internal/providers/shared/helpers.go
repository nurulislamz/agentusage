package shared

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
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

// FetchJSON performs an authenticated GET request and decodes the JSON response
// body into out. Returns the HTTP status code and response headers on success.
// For non-200 responses, returns an error with the status code.
// If client is nil a default client with a 30-second timeout is used.
func FetchJSON(ctx context.Context, url, apiKey string, out any, client *http.Client) (int, http.Header, error) {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, nil, fmt.Errorf("creating request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, resp.Header, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return resp.StatusCode, resp.Header, fmt.Errorf("reading body: %w", err)
	}

	if out != nil && len(body) > 0 {
		if err := json.Unmarshal(body, out); err != nil {
			return resp.StatusCode, resp.Header, fmt.Errorf("parsing response: %w", err)
		}
	}

	return resp.StatusCode, resp.Header, nil
}

// ProbeRateLimits performs a GET request to the given URL with Bearer auth,
// copies redacted headers to snap.Raw, applies standard status code handling
// (401/403 → StatusAuth, 429 → StatusLimited), and parses standard RPM/TPM
// rate-limit headers. If client is nil a default client with a 30-second
// timeout is used.
func ProbeRateLimits(ctx context.Context, url, apiKey string, snap *core.UsageSnapshot, client *http.Client) error {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("creating request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	for k, v := range RedactHeaders(resp.Header) {
		snap.Raw[k] = v
	}

	ApplyStatusFromResponse(resp, snap)
	if snap.Status == core.StatusAuth {
		return nil
	}

	ApplyStandardRateLimits(resp, snap)
	return nil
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
