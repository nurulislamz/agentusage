package core

import (
	"context"
	"os"
	"strings"
	"time"
)

type AccountConfig struct {
	ID        string `json:"id"`
	Provider  string `json:"provider"`
	Auth      string `json:"auth,omitempty"`        // "api_key", "oauth", "cli", "local", "token"
	APIKeyEnv string `json:"api_key_env,omitempty"` // env var name holding the API key
	APIKey    string `json:"api_key,omitempty"`     // direct inline API key
	Cookie    string `json:"cookie,omitempty"`      // direct inline session cookie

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
		return os.Getenv(c.APIKeyEnv)
	}
	return ""
}

// ProviderSpec identifies a provider and lists the quotas the dashboards show.
type ProviderSpec struct {
	ID, Name string
	// APIKey marks providers you sign in to by pasting an API key.
	APIKey    bool
	Dashboard DashboardWidget
}

// DashboardWidget lists a provider's quota metrics in display order.
type DashboardWidget []GaugeSpec

// GaugeSpec is a quota metric key and its label.
type GaugeSpec [2]string

type UsageProvider interface {
	ID() string
	Spec() ProviderSpec
	Fetch(ctx context.Context, acct AccountConfig) (UsageSnapshot, error)
}

// ChangeDetector is implemented by providers that can tell cheaply (stat
// calls only) that an account needs no new Fetch. An error counts as changed.
type ChangeDetector interface {
	HasChanged(acct AccountConfig, since time.Time) (bool, error)
}
