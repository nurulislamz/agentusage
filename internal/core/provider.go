package core

import (
	"context"
	"strings"
	"time"
)

type AccountConfig struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	Auth     string `json:"auth,omitempty"`     // "local", "oauth", "cli"
	Binary   string `json:"binary,omitempty"`   // CLI binary path
	BaseURL  string `json:"base_url,omitempty"` // configurable HTTP API base URL

	// ProviderPaths holds named provider-specific paths/URLs (e.g. "account_config").
	ProviderPaths map[string]string `json:"provider_paths,omitempty"`

	Token        string            `json:"-"` // runtime-only: access token (never persisted)
	RuntimeHints map[string]string `json:"-"` // runtime-only: detection metadata + local hints (never persisted)
}

// Path returns the named provider-specific path, checking ProviderPaths,
// then RuntimeHints (used by detectors), then fallback.
func (c AccountConfig) Path(key, fallback string) string {
	if v := c.ProviderPaths[key]; v != "" {
		return v
	}
	if v := c.RuntimeHints[key]; v != "" {
		return v
	}
	return fallback
}

// SetPath stores a named provider-specific path.
func (c *AccountConfig) SetPath(key, value string) {
	if c == nil || strings.TrimSpace(key) == "" || strings.TrimSpace(value) == "" {
		return
	}
	if c.ProviderPaths == nil {
		c.ProviderPaths = make(map[string]string)
	}
	c.ProviderPaths[strings.TrimSpace(key)] = strings.TrimSpace(value)
}

func (c AccountConfig) Hint(key, fallback string) string {
	if v := c.RuntimeHints[key]; v != "" {
		return v
	}
	return fallback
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

// PathMap returns a cleaned copy of ProviderPaths, or nil when empty.
func (c AccountConfig) PathMap() map[string]string {
	if len(c.ProviderPaths) == 0 {
		return nil
	}
	out := make(map[string]string, len(c.ProviderPaths))
	for key, value := range c.ProviderPaths {
		if k, v := strings.TrimSpace(key), strings.TrimSpace(value); k != "" && v != "" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ProviderSpec identifies a provider and lists the quotas the dashboards show.
type ProviderSpec struct {
	ID, Name  string
	Dashboard DashboardWidget
}

// DashboardWidget lists a provider's quota metrics as [key, label] pairs in display order.
type DashboardWidget [][2]string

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
