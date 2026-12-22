package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type AccountConfig struct {
	ID        string `json:"id"`
	Provider  string `json:"provider"`
	Auth      string `json:"auth,omitempty"`        // "api_key", "oauth", "cli", "local", "token", "browser_session"
	APIKeyEnv string `json:"api_key_env,omitempty"` // env var name holding the API key
	APIKey    string `json:"api_key,omitempty"`     // direct inline API key
	Cookie    string `json:"cookie,omitempty"`      // direct inline session cookie (e.g. for web console enrichment)

	// BrowserCookie identifies the (domain, cookie_name, source_browser)
	// triple used for browser-session-auth providers. Persisted alongside
	// the account config. The actual cookie value is never stored here —
	// it lives in the 0o600 credentials store, keyed by account ID.
	BrowserCookie *BrowserCookieRef `json:"browser_cookie,omitempty"`

	// Binary stores a CLI binary path for providers that execute a local command.
	// Provider-specific local data paths belong in ProviderPaths. Legacy Binary-based
	// data-path compatibility is handled inside the affected provider packages.
	Binary string `json:"binary,omitempty"`

	// BaseURL stores an HTTP API base URL for providers with configurable
	// endpoints. Provider-specific local data paths belong in ProviderPaths. Legacy
	// BaseURL-based data-path compatibility is handled inside provider packages.
	BaseURL string `json:"base_url,omitempty"`

	// ProviderPaths holds named provider-specific paths/URLs that are not part
	// of the shared account contract. Keys are provider-defined (for example
	// "tracking_db", "stats_cache", "account_config").
	ProviderPaths map[string]string `json:"provider_paths,omitempty"`

	// Paths is a legacy persisted alias for provider-specific paths. New code
	// should use ProviderPaths through Path/SetPath helpers.
	Paths map[string]string `json:"paths,omitempty"`

	Token        string            `json:"-"` // runtime-only: access token (never persisted)
	RuntimeHints map[string]string `json:"-"` // runtime-only: detection metadata + local hints (never persisted)
}

// Path returns the named provider-specific path. It checks ProviderPaths
// first, then the legacy Paths field, then RuntimeHints (which detectors use
// for transient locators), and finally the caller's fallback.
func (c AccountConfig) Path(key, fallback string) string {
	if c.ProviderPaths != nil {
		if v, ok := c.ProviderPaths[key]; ok && v != "" {
			return v
		}
	}
	if c.Paths != nil {
		if v, ok := c.Paths[key]; ok && v != "" {
			return v
		}
	}
	if c.RuntimeHints != nil {
		if v, ok := c.RuntimeHints[key]; ok && v != "" {
			return v
		}
	}
	if fallback != "" {
		return fallback
	}
	return ""
}

// SetPath stores a named provider-specific path.
func (c *AccountConfig) SetPath(key, value string) {
	if c == nil || strings.TrimSpace(key) == "" || strings.TrimSpace(value) == "" {
		return
	}
	if c.ProviderPaths == nil {
		c.ProviderPaths = make(map[string]string)
	}
	c.ProviderPaths[key] = strings.TrimSpace(value)
}

func (c AccountConfig) Hint(key, fallback string) string {
	if c.RuntimeHints != nil {
		if v, ok := c.RuntimeHints[key]; ok && v != "" {
			return v
		}
	}
	if fallback != "" {
		return fallback
	}
	return ""
}

func (c *AccountConfig) SetHint(key, value string) {
	if c == nil || strings.TrimSpace(key) == "" || strings.TrimSpace(value) == "" {
		return
	}
	if c.RuntimeHints == nil {
		c.RuntimeHints = make(map[string]string)
	}
	c.RuntimeHints[strings.TrimSpace(key)] = strings.TrimSpace(value)
}

// PathMap returns a merged copy of provider-local paths, preferring
// ProviderPaths over legacy Paths.
func (c AccountConfig) PathMap() map[string]string {
	if len(c.ProviderPaths) == 0 && len(c.Paths) == 0 {
		return nil
	}
	out := make(map[string]string, len(c.ProviderPaths)+len(c.Paths))
	for key, value := range c.Paths {
		trimmedKey := strings.TrimSpace(key)
		trimmedValue := strings.TrimSpace(value)
		if trimmedKey == "" || trimmedValue == "" {
			continue
		}
		out[trimmedKey] = trimmedValue
	}
	for key, value := range c.ProviderPaths {
		trimmedKey := strings.TrimSpace(key)
		trimmedValue := strings.TrimSpace(value)
		if trimmedKey == "" || trimmedValue == "" {
			continue
		}
		out[trimmedKey] = trimmedValue
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (c AccountConfig) ResolveAPIKey() string {
	if c.APIKey != "" {
		return c.APIKey
	}
	if c.Token != "" {
		return c.Token
	}
	if c.APIKeyEnv != "" {
		if v := os.Getenv(c.APIKeyEnv); v != "" {
			return v
		}
	}
	if c.Provider == "opencode" || strings.HasPrefix(c.ID, "opencode-") {
		if k := resolveOpenCodeAuthKey(c.ID); k != "" {
			return k
		}
	}
	if c.Provider == "command_code" || strings.HasPrefix(c.ID, "command_code") || strings.HasPrefix(c.ID, "cmdc") {
		if k := resolveCommandCodeAuthKey(); k != "" {
			return k
		}
	}
	return ""
}

func resolveOpenCodeAuthKey(accountID string) string {
	home, _ := os.UserHomeDir()
	if home == "" {
		return ""
	}
	var candidatePaths []string
	if strings.HasPrefix(accountID, "opencode-") {
		box := strings.TrimPrefix(accountID, "opencode-")
		candidatePaths = append(candidatePaths, filepath.Join(home, ".opencode-containers", box, "share", "auth.json"))
	}
	candidatePaths = append(candidatePaths,
		filepath.Join(home, ".local", "share", "opencode", "auth.json"),
		filepath.Join(home, ".opencode-containers", "mohammed", "share", "auth.json"),
		filepath.Join(home, ".opencode-containers", "nurulz", "share", "auth.json"),
	)
	for _, p := range candidatePaths {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var payload map[string]struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			continue
		}
		for _, k := range []string{"opencode-go", "opencode"} {
			if entry, ok := payload[k]; ok && strings.TrimSpace(entry.Key) != "" {
				return strings.TrimSpace(entry.Key)
			}
		}
	}
	return ""
}

func resolveCommandCodeAuthKey() string {
	if envVal := os.Getenv("COMMAND_CODE_API_KEY"); strings.TrimSpace(envVal) != "" {
		return strings.TrimSpace(envVal)
	}
	home, _ := os.UserHomeDir()
	if home == "" {
		return ""
	}
	authPath := filepath.Join(home, ".commandcode", "auth.json")
	if raw, err := os.ReadFile(authPath); err == nil {
		var payload map[string]any
		if json.Unmarshal(raw, &payload) == nil {
			if k, ok := payload["apiKey"].(string); ok && strings.TrimSpace(k) != "" {
				return strings.TrimSpace(k)
			}
			if k, ok := payload["key"].(string); ok && strings.TrimSpace(k) != "" {
				return strings.TrimSpace(k)
			}
		}
	}
	secPath := filepath.Join(home, ".secrets", "commandcode.env")
	if raw, err := os.ReadFile(secPath); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "COMMAND_CODE_API_KEY=") {
				k := strings.TrimPrefix(line, "COMMAND_CODE_API_KEY=")
				k = strings.Trim(k, `"' `)
				if k != "" {
					return k
				}
			}
		}
	}
	return ""
}

type ProviderInfo struct {
	Name         string   // e.g. "OpenAI", "Anthropic"
	Capabilities []string // "headers", "cli_stats", "usage_endpoint", "credits_endpoint"
	DocURL       string   // link to vendor's rate-limit documentation
}

type UsageProvider interface {
	ID() string

	Describe() ProviderInfo

	// Spec defines provider-level auth/setup metadata and presentation defaults.
	Spec() ProviderSpec

	// DashboardWidget lists the quota metrics to show and their labels.
	DashboardWidget() DashboardWidget

	Fetch(ctx context.Context, acct AccountConfig) (UsageSnapshot, error)
}

// ChangeDetector is an optional interface that UsageProvider implementations
// may implement to skip expensive Fetch() calls when data hasn't changed.
// Implementations should be cheap (stat() calls, not file reads).
// On error, callers assume changed=true (safe fallback).
type ChangeDetector interface {
	HasChanged(acct AccountConfig, since time.Time) (bool, error)
}

type ProviderAuthType string

const (
	ProviderAuthTypeAPIKey ProviderAuthType = "api_key"
	ProviderAuthTypeOAuth  ProviderAuthType = "oauth"
	ProviderAuthTypeCLI    ProviderAuthType = "cli"
	ProviderAuthTypeLocal  ProviderAuthType = "local"
	ProviderAuthTypeToken  ProviderAuthType = "token"
	// ProviderAuthTypeBrowserSession means the provider authenticates via a
	// session cookie extracted from the user's logged-in browser. Used for
	// dashboard-gated providers that don't accept bearer tokens for billing /
	// usage / account endpoints (OpenAI platform, Anthropic console, OpenCode
	// console, Perplexity console, Google AI Studio).
	ProviderAuthTypeBrowserSession ProviderAuthType = "browser_session"
)

// BrowserCookieRef points at the (domain, cookie name) pair agentUsage should
// extract from the user's browser to authenticate console-API requests for a
// provider. The actual cookie value is never persisted in this struct — it
// lives in the credentials store and is re-extracted from the browser on
// every poll.
type BrowserCookieRef struct {
	// Domain the cookie is set on (e.g. ".opencode.ai", ".perplexity.ai").
	// Leading dot is optional; matchers normalize.
	Domain string `json:"domain,omitempty"`
	// CookieName is the literal cookie name (e.g. "auth",
	// "__Secure-next-auth.session-token").
	CookieName string `json:"cookie_name,omitempty"`
	// SourceBrowser is the browser the cookie was last extracted from
	// ("chrome", "firefox", "safari", "edge", "brave"). Auto-discovered on
	// first connect; persisted so subsequent polls go straight to that
	// browser instead of probing all.
	SourceBrowser string `json:"source_browser,omitempty"`
}

// ProviderAuthSpec defines how a provider authenticates and how users configure it.
type ProviderAuthSpec struct {
	Type             ProviderAuthType
	APIKeyEnv        string
	DefaultAccountID string

	// SupplementalTypes lists additional auth methods the provider can use
	// alongside Type. Most providers leave this nil — only relevant when a
	// provider supports multiple credential paths (e.g. OpenCode supports
	// both API-key probe of the Zen surface AND a richer browser-session
	// probe of its console RPCs).
	SupplementalTypes []ProviderAuthType

	// BrowserCookieDomain / BrowserCookieName describe the cookie the
	// provider's browser-session auth path reads. Required when Type or
	// SupplementalTypes contain ProviderAuthTypeBrowserSession.
	BrowserCookieDomain string
	BrowserCookieName   string

	// BrowserConsoleURL is the URL agentUsage opens in the user's default
	// browser when they click "Connect via browser" for this provider.
	// Optional — falls back to "https://" + BrowserCookieDomain if empty.
	BrowserConsoleURL string
}

// ProviderSetupSpec describes setup entry points and quickstart instructions.
type ProviderSetupSpec struct {
	DocsURL    string
	Quickstart []string
}

// ProviderSpec is the canonical provider definition used for registration and UI metadata.
type ProviderSpec struct {
	ID        string
	Info      ProviderInfo
	Auth      ProviderAuthSpec
	Setup     ProviderSetupSpec
	Dashboard DashboardWidget
}

// DashboardWidget says which of a provider's metrics the dashboards show.
type DashboardWidget struct {
	// GaugePriority lists the quota metrics to show, in display order.
	GaugePriority []string
	// MetricLabelOverrides maps metric keys to display names.
	MetricLabelOverrides map[string]string
}

// IsZero reports whether the widget was left unset.
func (w DashboardWidget) IsZero() bool {
	return len(w.GaugePriority) == 0 && len(w.MetricLabelOverrides) == 0
}

// DefaultDashboardWidget is used by providers that don't define their own.
func DefaultDashboardWidget() DashboardWidget {
	return DashboardWidget{
		GaugePriority: []string{"spend_limit", "plan_spend", "credits", "credit_balance"},
		MetricLabelOverrides: map[string]string{
			"plan_percent_used":    "Plan Used",
			"plan_total_spend_usd": "Total Plan Spend",
			"spend_limit":          "Spend Limit",
			"individual_spend":     "Individual Spend",
		},
	}
}
