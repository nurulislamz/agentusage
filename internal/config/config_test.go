package config

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nurulislamz/agentusage/internal/core"
)

func setTempHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	return home
}

func writeSettingsJSON(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write settings.json: %v", err)
	}
	return path
}

func loadConfigJSON(t *testing.T, content string) Config {
	t.Helper()
	cfg, err := loadFrom(writeSettingsJSON(t, content))
	if err != nil {
		t.Fatalf("loadFrom() error: %v", err)
	}
	return cfg
}

func TestDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.UI.RefreshIntervalSeconds != 30 || cfg.UI.WarnThreshold != 0.20 || cfg.UI.CritThreshold != 0.05 {
		t.Errorf("unexpected UI defaults: %+v", cfg.UI)
	}
	if cfg.Theme != "Gruvbox" || cfg.Dashboard.UsageMode != UsageModeRemaining || !cfg.AutoDetect || cfg.Serve.ListenAddr != "" {
		t.Errorf("unexpected defaults: %+v", cfg)
	}
}

func TestLoadFrom_MissingAndInvalid(t *testing.T) {
	cfg, err := loadFrom(filepath.Join(t.TempDir(), "nonexistent.json"))
	if err != nil || cfg.Theme != "Gruvbox" || cfg.UI.RefreshIntervalSeconds != 30 {
		t.Fatalf("missing file = %+v, err=%v", cfg, err)
	}

	cfg, err = loadFrom(writeSettingsJSON(t, `{not json`))
	if err == nil || cfg.Theme != "Gruvbox" {
		t.Fatalf("invalid JSON = %+v, err=%v", cfg, err)
	}
}

func TestLoadFrom_ValidAndNormalization(t *testing.T) {
	cfg := loadConfigJSON(t, `{
  "ui": {"refresh_interval_seconds": 10, "warn_threshold": 0.30, "crit_threshold": 0.10},
  "theme": "Nord",
  "auto_detect": false,
  "accounts": [
    {"id": "claude-code", "provider": "claude_code"},
    {"id": "claude-code", "provider": "claude_code"},
    {"id": "codex-cli", "provider": "codex"}
  ],
  "dashboard": {
    "providers": [
      {"account_id": "claude-code"},
      {"account_id": "codex-cli", "enabled": false},
      {"account_id": "claude-code"},
      {"account_id": "   "}
    ]
  }
}`)
	if cfg.UI.RefreshIntervalSeconds != 10 || cfg.UI.WarnThreshold != 0.30 || cfg.Theme != "Nord" || cfg.AutoDetect {
		t.Errorf("unexpected loaded config: %+v", cfg)
	}
	if len(cfg.Accounts) != 2 || cfg.Accounts[0].ID != "claude-code" || cfg.Accounts[1].ID != "codex-cli" {
		t.Errorf("accounts = %+v", cfg.Accounts)
	}
	if len(cfg.Dashboard.Providers) != 2 || !cfg.Dashboard.Providers[0].Enabled || cfg.Dashboard.Providers[1].Enabled {
		t.Errorf("dashboard.providers = %+v", cfg.Dashboard.Providers)
	}

	emptyTheme := loadConfigJSON(t, `{"theme":""}`)
	if emptyTheme.Theme != "Gruvbox" {
		t.Errorf("empty theme = %q, want Gruvbox", emptyTheme.Theme)
	}

	zeroUI := loadConfigJSON(t, `{"ui":{"refresh_interval_seconds":0,"warn_threshold":0,"crit_threshold":-0.5}}`)
	if zeroUI.UI.RefreshIntervalSeconds != 30 || zeroUI.UI.WarnThreshold != 0.20 || zeroUI.UI.CritThreshold != 0.05 {
		t.Errorf("zero/neg UI = %+v", zeroUI.UI)
	}

	clamped := loadConfigJSON(t, `{"ui":{"warn_threshold":1.5,"crit_threshold":2.0}}`)
	if clamped.UI.WarnThreshold != 1.0 || clamped.UI.CritThreshold != 1.0 {
		t.Errorf("clamped UI = %+v", clamped.UI)
	}
}

func TestSaveTo_SymlinksAndAtomic(t *testing.T) {
	realDir := t.TempDir()
	realPath := filepath.Join(realDir, "settings.json")
	midPath := filepath.Join(t.TempDir(), "mid.json")
	linkPath := filepath.Join(t.TempDir(), "settings.json")

	cfg := DefaultConfig()
	cfg.Theme = "Dracula"
	if err := saveTo(realPath, cfg); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(realPath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, err=%v", info, err)
	}
	if err := os.Symlink(realPath, midPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(midPath, linkPath); err != nil {
		t.Fatal(err)
	}

	cfg.Theme = "Synthwave '84"
	if err := saveTo(linkPath, cfg); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(linkPath); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("symlink was replaced instead of followed")
	}
	if loaded, err := loadFrom(realPath); err != nil || loaded.Theme != "Synthwave '84" {
		t.Fatalf("loaded = %+v, err=%v", loaded, err)
	}

	broken := filepath.Join(t.TempDir(), "broken.json")
	if err := os.Symlink(filepath.Join(t.TempDir(), "missing.json"), broken); err != nil {
		t.Fatal(err)
	}
	if err := saveTo(broken, DefaultConfig()); err == nil {
		t.Fatal("expected error saving through broken symlink")
	}
}

func TestSaveModifiersAndConcurrency(t *testing.T) {
	setTempHome(t)

	cfg := DefaultConfig()
	cfg.AutoDetect = false
	cfg.Theme = "Dracula"
	if err := Save(cfg); err != nil {
		t.Fatal(err)
	}

	if err := SaveTheme("Nord"); err != nil {
		t.Fatal(err)
	}
	if err := SaveAutoDetected([]core.AccountConfig{{ID: "auto-1", Provider: "codex"}}); err != nil {
		t.Fatal(err)
	}
	if err := SaveDashboardProviders([]DashboardProviderConfig{
		{AccountID: "codex-cli", Enabled: true},
		{AccountID: "cursor", Enabled: false},
		{AccountID: "codex-cli", Enabled: false},
	}); err != nil {
		t.Fatal(err)
	}
	if err := SaveDashboardProviderOrder([]string{"cursor", "antigravity", "cursor", "  ", "codex"}); err != nil {
		t.Fatal(err)
	}
	if err := SaveDashboardUsageMode(UsageModeUsed); err != nil {
		t.Fatal(err)
	}

	loaded, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Theme != "Nord" || loaded.AutoDetect {
		t.Errorf("theme/autodetect = %q/%v", loaded.Theme, loaded.AutoDetect)
	}
	if len(loaded.AutoDetectedAccounts) != 1 || loaded.AutoDetectedAccounts[0].ID != "auto-1" {
		t.Errorf("auto_detected = %+v", loaded.AutoDetectedAccounts)
	}
	if len(loaded.Dashboard.Providers) != 2 || !loaded.Dashboard.Providers[0].Enabled || loaded.Dashboard.Providers[1].Enabled {
		t.Errorf("providers = %+v", loaded.Dashboard.Providers)
	}
	if len(loaded.Dashboard.ProviderOrder) != 3 || loaded.Dashboard.ProviderOrder[0] != "cursor" || loaded.Dashboard.ProviderOrder[2] != "codex" {
		t.Errorf("provider_order = %+v", loaded.Dashboard.ProviderOrder)
	}
	if loaded.Dashboard.UsageMode != UsageModeUsed {
		t.Errorf("usage_mode = %q", loaded.Dashboard.UsageMode)
	}

	var wg sync.WaitGroup
	themes := []string{"Nord", "Dracula", "Synthwave '84", "Gruvbox"}
	for i := range 20 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_ = SaveTheme(themes[idx%len(themes)])
		}(i)
	}
	wg.Wait()
	if _, err := Load(); err != nil {
		t.Fatalf("config corrupted after concurrent writes: %v", err)
	}
}

func TestNormalizeUsageMode(t *testing.T) {
	for input, want := range map[string]string{
		"":          UsageModeRemaining,
		"remaining": UsageModeRemaining,
		"REMAINING": UsageModeRemaining,
		"used":      UsageModeUsed,
		"  USED  ":  UsageModeUsed,
		"invalid":   UsageModeRemaining,
	} {
		if got := NormalizeUsageMode(input); got != want {
			t.Errorf("NormalizeUsageMode(%q) = %q, want %q", input, got, want)
		}
	}
}
