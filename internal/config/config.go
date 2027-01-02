// Package config reads and writes settings.json and credentials.json.
package config

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

const (
	UsageModeRemaining = "remaining"
	UsageModeUsed      = "used"
)

// Config is settings.json.
type Config struct {
	UI                   UIConfig             `json:"ui"`
	Theme                string               `json:"theme"`
	Dashboard            DashboardConfig      `json:"dashboard"`
	AutoDetect           bool                 `json:"auto_detect"`
	Accounts             []core.AccountConfig `json:"accounts"`
	AutoDetectedAccounts []core.AccountConfig `json:"auto_detected_accounts"`
	Serve                ServeConfig          `json:"serve"`
}

type UIConfig struct {
	RefreshIntervalSeconds int `json:"refresh_interval_seconds"`
	// A quota turns yellow or red when this fraction of it is left.
	WarnThreshold float64 `json:"warn_threshold"`
	CritThreshold float64 `json:"crit_threshold"`
}

type DashboardConfig struct {
	Providers     []DashboardProviderConfig `json:"providers"` // account order and visibility
	UsageMode     string                    `json:"usage_mode,omitempty"`
	ProviderOrder []string                  `json:"provider_order,omitempty"`
}

type DashboardProviderConfig struct {
	AccountID string `json:"account_id"`
	Enabled   bool   `json:"enabled"` // false hides the account; a missing value means true
}

func (p *DashboardProviderConfig) UnmarshalJSON(data []byte) error {
	type plain DashboardProviderConfig
	p.Enabled = true
	return json.Unmarshal(data, (*plain)(p))
}

// ServeConfig holds the defaults of `agentusage serve`. The token is only ever
// read from AGENTUSAGE_SERVE_TOKEN.
type ServeConfig struct {
	ListenAddr string `json:"listen_addr"`         // empty means 127.0.0.1:8080
	BasePath   string `json:"base_path,omitempty"` // URL prefix behind a reverse proxy
}

func DefaultConfig() Config {
	return Config{
		AutoDetect: true,
		Theme:      "Gruvbox",
		UI:         UIConfig{RefreshIntervalSeconds: 30, WarnThreshold: 0.20, CritThreshold: 0.05},
		Dashboard:  DashboardConfig{UsageMode: UsageModeRemaining},
	}
}

// Dir is ~/.config/agentusage (XDG_CONFIG_HOME is intentionally not honored).
func Dir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "agentusage")
}

func Path() string            { return filepath.Join(Dir(), "settings.json") }
func CredentialsPath() string { return filepath.Join(Dir(), "credentials.json") }

// StateDir holds snapshots and logs: $XDG_STATE_HOME/agentusage, or
// ~/.local/state/agentusage.
func StateDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(core.FirstNonEmpty(os.Getenv("XDG_STATE_HOME"), filepath.Join(home, ".local", "state")), "agentusage")
}

// SnapshotsPath is the file with the latest reading of every account.
func SnapshotsPath() string { return filepath.Join(StateDir(), "snapshots.json") }

// Load returns the saved settings, or the defaults when there are none or they
// can't be read (with the error).
func Load() (Config, error) {
	cfg := DefaultConfig()
	if err := readJSON(Path(), &cfg); err != nil {
		return DefaultConfig(), err
	}
	def := DefaultConfig()
	if cfg.UI.RefreshIntervalSeconds <= 0 {
		cfg.UI.RefreshIntervalSeconds = def.UI.RefreshIntervalSeconds
	}
	threshold := func(v, def float64) float64 {
		if v <= 0 {
			return def
		}
		return min(v, 1)
	}
	cfg.UI.WarnThreshold = threshold(cfg.UI.WarnThreshold, def.UI.WarnThreshold)
	cfg.UI.CritThreshold = threshold(cfg.UI.CritThreshold, def.UI.CritThreshold)
	cfg.Theme = cmp.Or(cfg.Theme, def.Theme)
	cfg.Accounts = uniq(cfg.Accounts, func(a *core.AccountConfig) *string { return &a.ID })
	cfg.AutoDetectedAccounts = uniq(cfg.AutoDetectedAccounts, func(a *core.AccountConfig) *string { return &a.ID })
	cfg.Dashboard.Providers = uniq(cfg.Dashboard.Providers, func(p *DashboardProviderConfig) *string { return &p.AccountID })
	if cfg.Dashboard.UsageMode = strings.ToLower(strings.TrimSpace(cfg.Dashboard.UsageMode)); cfg.Dashboard.UsageMode != UsageModeUsed {
		cfg.Dashboard.UsageMode = UsageModeRemaining
	}
	return cfg, nil
}

// uniq trims every item's ID and drops items with none or a repeated one.
func uniq[T any](items []T, id func(*T) *string) []T {
	seen, out := map[string]bool{"": true}, items[:0]
	for _, item := range items {
		key := id(&item)
		*key = strings.TrimSpace(*key)
		if !seen[*key] {
			seen[*key] = true
			out = append(out, item)
		}
	}
	return out
}

// Interval is the time between polls of an account.
func (c Config) Interval() time.Duration {
	return time.Duration(c.UI.RefreshIntervalSeconds) * time.Second
}

// Hidden reports whether the user hid the account from the dashboards.
func (c Config) Hidden(accountID string) bool {
	for _, p := range c.Dashboard.Providers {
		if p.AccountID == accountID {
			return !p.Enabled
		}
	}
	return false
}

// SetAccountVisibility sets whether accountID is shown on the dashboards.
func (c *Config) SetAccountVisibility(accountID string, enabled bool) {
	entry := DashboardProviderConfig{AccountID: accountID, Enabled: enabled}
	if i := slices.IndexFunc(c.Dashboard.Providers, func(p DashboardProviderConfig) bool { return p.AccountID == accountID }); i >= 0 {
		c.Dashboard.Providers[i] = entry
	} else {
		c.Dashboard.Providers = append(c.Dashboard.Providers, entry)
	}
}

// RemoveAccount drops accountID from the configured and detected lists and
// hides it so auto-detection does not bring it back.
func (c *Config) RemoveAccount(accountID string) {
	drop := func(a core.AccountConfig) bool { return a.ID == accountID }
	c.Accounts = slices.DeleteFunc(c.Accounts, drop)
	c.AutoDetectedAccounts = slices.DeleteFunc(c.AutoDetectedAccounts, drop)
	c.SetAccountVisibility(accountID, false)
}

// Modify changes the saved settings.
func Modify(change func(*Config)) error {
	return locked(func() error {
		cfg, err := Load()
		if err != nil {
			return err
		}
		change(&cfg)
		path := Path()
		if _, err := os.Lstat(path); err == nil {
			// Write through a symlink instead of replacing it.
			if path, err = filepath.EvalSymlinks(path); err != nil {
				return fmt.Errorf("config: %w", err)
			}
		}
		return writeJSON(path, cfg)
	})
}

// Credentials is credentials.json.
type Credentials struct {
	OAuth map[string]OAuthToken `json:"oauth,omitempty"` // by account ID
	Keys  json.RawMessage       `json:"keys,omitempty"`  // of removed providers; unused, but not ours to delete
}

// OAuthToken is a sign-in agentusage obtained itself (`agentusage login claude`).
type OAuthToken struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	ExpiresAt    string `json:"expires_at,omitempty"`
	Scope        string `json:"scope,omitempty"`
}

func LoadCredentials() (Credentials, error) {
	var creds Credentials
	err := readJSON(CredentialsPath(), &creds)
	if creds.OAuth == nil {
		creds.OAuth = map[string]OAuthToken{}
	}
	return creds, err
}

func SaveOAuthToken(accountID string, token OAuthToken) error {
	return modifyOAuth(func(oauth map[string]OAuthToken) { oauth[accountID] = token })
}

// DeleteOAuthToken removes an account's sign-in. Safe when absent.
func DeleteOAuthToken(accountID string) error {
	return modifyOAuth(func(oauth map[string]OAuthToken) { delete(oauth, accountID) })
}

// ReplaceOAuthToken writes next only when the account still holds previous's
// refresh token (the one a renewal just used). If a login or logout won the
// race, credentials are left alone and replaced is false.
func ReplaceOAuthToken(accountID string, previous, next OAuthToken) (current OAuthToken, replaced bool, err error) {
	err = locked(func() error {
		creds, err := LoadCredentials()
		if err != nil {
			return err
		}
		cur := creds.OAuth[accountID]
		if cur.RefreshToken != previous.RefreshToken {
			current, replaced = cur, false
			return nil
		}
		creds.OAuth[accountID] = next
		if err := writeJSON(CredentialsPath(), creds); err != nil {
			return err
		}
		current, replaced = next, true
		return nil
	})
	return current, replaced, err
}

func modifyOAuth(change func(map[string]OAuthToken)) error {
	return locked(func() error {
		creds, err := LoadCredentials()
		if err != nil {
			return err
		}
		change(creds.OAuth)
		return writeJSON(CredentialsPath(), creds)
	})
}

// locked runs a read-modify-write that no other one, in this or another
// process, can interleave with.
func locked(change func() error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	lock, err := core.Lock(ctx, filepath.Join(Dir(), ".lock"))
	if err != nil {
		return fmt.Errorf("config: lock: %w", err)
	}
	defer lock.Close()
	return change()
}

// readJSON decodes a file into out, leaving it alone when there is no file.
func readJSON(path string, out any) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err == nil {
		err = json.Unmarshal(data, out)
	}
	if err != nil {
		return fmt.Errorf("config: read %s: %w", path, err)
	}
	return nil
}

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err == nil {
		err = core.WriteFileAtomic(path, append(data, '\n'))
	}
	if err != nil {
		return fmt.Errorf("config: write %s: %w", path, err)
	}
	return nil
}
