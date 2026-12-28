package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nurulislamz/agentusage/internal/core"
)

type UIConfig struct {
	RefreshIntervalSeconds int     `json:"refresh_interval_seconds"`
	WarnThreshold          float64 `json:"warn_threshold"`
	CritThreshold          float64 `json:"crit_threshold"`
}

type DashboardProviderConfig struct {
	AccountID string `json:"account_id"`
	Enabled   bool   `json:"enabled"`
}

const (
	UsageModeRemaining = "remaining"
	UsageModeUsed      = "used"
)

func (p *DashboardProviderConfig) UnmarshalJSON(data []byte) error {
	var raw struct {
		AccountID string `json:"account_id"`
		Enabled   *bool  `json:"enabled"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	p.AccountID = raw.AccountID
	p.Enabled = raw.Enabled == nil || *raw.Enabled
	return nil
}

type DashboardConfig struct {
	Providers     []DashboardProviderConfig `json:"providers"`
	UsageMode     string                    `json:"usage_mode,omitempty"`
	ProviderOrder []string                  `json:"provider_order,omitempty"`
}

// ServeConfig configures the local web dashboard started by `agentusage serve`.
type ServeConfig struct {
	// ListenAddr is the TCP address to bind. Empty means 127.0.0.1:8080 at
	// runtime. Overridden by --listen.
	ListenAddr string `json:"listen_addr"`
	// BasePath is an optional URL prefix (e.g. "/agentusage") for reverse
	// proxies such as Tailscale Serve. Empty or "/" means the app is at "/".
	// Overridden by --base-path or AGENTUSAGE_SERVE_BASE_PATH. No trailing slash.
	BasePath string `json:"base_path,omitempty"`
	// AuthToken is the optional Bearer token required on /api/v1/* endpoints.
	// It must NOT be persisted to settings.json — supply it via
	// AGENTUSAGE_SERVE_TOKEN at runtime. Empty disables auth.
	AuthToken string `json:"-"`
}

type Config struct {
	UI                   UIConfig             `json:"ui"`
	Theme                string               `json:"theme"`
	Dashboard            DashboardConfig      `json:"dashboard"`
	AutoDetect           bool                 `json:"auto_detect"`
	Accounts             []core.AccountConfig `json:"accounts"`
	AutoDetectedAccounts []core.AccountConfig `json:"auto_detected_accounts"`
	Serve                ServeConfig          `json:"serve,omitempty"`
}

func DefaultConfig() Config {
	return Config{
		AutoDetect: true,
		Theme:      "Gruvbox",
		UI: UIConfig{
			RefreshIntervalSeconds: 30,
			WarnThreshold:          0.20,
			CritThreshold:          0.05,
		},
		Dashboard: DashboardConfig{UsageMode: UsageModeRemaining},
	}
}

// ConfigDir returns ~/.config/agentusage (XDG_CONFIG_HOME is intentionally not honored).
func ConfigDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "agentusage")
}

// DefaultStateDir resolves the agentUsage state directory (snapshots, socket,
// logs): XDG_STATE_HOME when set, else ~/.local/state/agentusage.
func DefaultStateDir() (string, error) {
	if base := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); base != "" {
		return filepath.Join(base, "agentusage"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("config: resolve home dir: %w", err)
	}
	return filepath.Join(home, ".local", "state", "agentusage"), nil
}

// DefaultSnapshotsPath returns the path to the JSON file holding the latest reading per account.
func DefaultSnapshotsPath() (string, error) {
	stateDir, err := DefaultStateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(stateDir, "snapshots.json"), nil
}

// DefaultSocketPath returns the path to the daemon Unix domain socket.
func DefaultSocketPath() (string, error) {
	stateDir, err := DefaultStateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(stateDir, "telemetry.sock"), nil
}

func ConfigPath() string {
	return filepath.Join(ConfigDir(), "settings.json")
}

func Load() (Config, error) {
	return loadFrom(ConfigPath())
}

func loadFrom(path string) (Config, error) {
	cfg := DefaultConfig()

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, fmt.Errorf("reading config: %w", err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return DefaultConfig(), fmt.Errorf("parsing config %s: %w", path, err)
	}

	cfg.UI = normalizeUIConfig(cfg.UI)
	if cfg.Theme == "" {
		cfg.Theme = DefaultConfig().Theme
	}
	cfg.Accounts = normalizeAccounts(cfg.Accounts)
	cfg.AutoDetectedAccounts = normalizeAccounts(cfg.AutoDetectedAccounts)
	cfg.Dashboard.Providers = normalizeDashboardProviders(cfg.Dashboard.Providers)
	cfg.Dashboard.UsageMode = NormalizeUsageMode(cfg.Dashboard.UsageMode)
	return cfg, nil
}

func clampThreshold(name string, val, fallback float64) float64 {
	if val <= 0 {
		core.Tracef("config: %s=%f is invalid, using default %f", name, val, fallback)
		return fallback
	}
	if val > 1 {
		core.Tracef("config: %s=%f exceeds 1.0, clamping to 1.0", name, val)
		return 1.0
	}
	return val
}

func normalizeUIConfig(in UIConfig) UIConfig {
	defaults := DefaultConfig().UI
	if in.RefreshIntervalSeconds <= 0 {
		core.Tracef("config: refresh_interval_seconds=%d is invalid, using default %d",
			in.RefreshIntervalSeconds, defaults.RefreshIntervalSeconds)
		in.RefreshIntervalSeconds = defaults.RefreshIntervalSeconds
	}
	in.WarnThreshold = clampThreshold("warn_threshold", in.WarnThreshold, defaults.WarnThreshold)
	in.CritThreshold = clampThreshold("crit_threshold", in.CritThreshold, defaults.CritThreshold)
	return in
}

func dedupeByID[T any](in []T, idOf func(*T) string, prepare func(*T)) []T {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]T, 0, len(in))
	for _, item := range in {
		if prepare != nil {
			prepare(&item)
		}
		id := strings.TrimSpace(idOf(&item))
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, item)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizeAccounts(in []core.AccountConfig) []core.AccountConfig {
	return dedupeByID(in, func(a *core.AccountConfig) string { return a.ID }, func(a *core.AccountConfig) {
		a.ID = strings.TrimSpace(a.ID)
	})
}

func normalizeDashboardProviders(in []DashboardProviderConfig) []DashboardProviderConfig {
	return dedupeByID(in, func(p *DashboardProviderConfig) string { return p.AccountID }, func(p *DashboardProviderConfig) {
		p.AccountID = strings.TrimSpace(p.AccountID)
	})
}

// NormalizeUsageMode returns UsageModeUsed when mode is "used", else UsageModeRemaining.
func NormalizeUsageMode(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), UsageModeUsed) {
		return UsageModeUsed
	}
	return UsageModeRemaining
}

// saveMu guards every code path that writes the config file.
var saveMu sync.Mutex

func Save(cfg Config) error {
	return saveTo(ConfigPath(), cfg)
}

func saveTo(path string, cfg Config) error {
	saveMu.Lock()
	defer saveMu.Unlock()
	return saveLocked(path, cfg)
}

func saveLocked(path string, cfg Config) error {
	target := path
	if _, err := os.Lstat(path); err == nil {
		// Resolve the full symlink chain so the write lands on the real file
		// instead of replacing the symlink itself.
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return fmt.Errorf("resolving config path %s: %w", path, err)
		}
		target = resolved
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat config: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return fmt.Errorf("creating config dir: %w", err)
	}

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling config: %w", err)
	}
	if err := core.WriteFileAtomic(target, append(data, '\n')); err != nil {
		return fmt.Errorf("writing config: %w", err)
	}
	return nil
}

// modifyConfig performs an atomic read-modify-write on the config file.
func modifyConfig(mutate func(*Config)) error {
	path := ConfigPath()
	saveMu.Lock()
	defer saveMu.Unlock()

	cfg, err := loadFrom(path)
	if err != nil {
		return fmt.Errorf("modifyConfig: reading current config: %w", err)
	}
	mutate(&cfg)
	return saveLocked(path, cfg)
}

func SaveTheme(theme string) error {
	return modifyConfig(func(cfg *Config) { cfg.Theme = theme })
}

func SaveDashboardProviders(providers []DashboardProviderConfig) error {
	return modifyConfig(func(cfg *Config) {
		cfg.Dashboard.Providers = normalizeDashboardProviders(providers)
	})
}

func SaveDashboardProviderOrder(order []string) error {
	clean := dedupeByID(order, func(s *string) string { return *s }, func(s *string) { *s = strings.TrimSpace(*s) })
	return modifyConfig(func(cfg *Config) {
		cfg.Dashboard.ProviderOrder = clean
	})
}

func SaveDashboardUsageMode(mode string) error {
	return modifyConfig(func(cfg *Config) {
		cfg.Dashboard.UsageMode = NormalizeUsageMode(mode)
	})
}

func SaveAutoDetected(accounts []core.AccountConfig) error {
	return modifyConfig(func(cfg *Config) { cfg.AutoDetectedAccounts = accounts })
}
