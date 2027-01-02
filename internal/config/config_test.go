package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/nurulislamz/agentusage/internal/testutil"
)

// settings gives the test its own home with these settings.
func settings(t *testing.T, content string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	testutil.Write(t, content, Path())
}

func TestLoad(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if cfg, err := Load(); err != nil || !reflect.DeepEqual(cfg, DefaultConfig()) {
		t.Errorf("without a file: %+v, %v", cfg, err)
	}
	settings(t, `{"theme":"Nord", not json`)
	if cfg, err := Load(); err == nil || !strings.Contains(err.Error(), Path()) || !reflect.DeepEqual(cfg, DefaultConfig()) {
		t.Errorf("with a broken file: %+v, %v", cfg, err)
	}

	settings(t, `{"ui":{"refresh_interval_seconds":10,"warn_threshold":0.3,"crit_threshold":0.1},"theme":"Nord","auto_detect":false,
		"accounts":[{"id":" a ","provider":"codex","provider_paths":{"config_dir":"/x"}},{"id":"a","provider":"cursor"},{"id":"b"}],
		"dashboard":{"usage_mode":" USED ","providers":[{"account_id":"a"},{"account_id":"b","enabled":false},{"account_id":"a","enabled":false},{"account_id":" "}]}}`)
	cfg, err := Load()
	if err != nil || cfg.UI != (UIConfig{10, 0.3, 0.1}) || cfg.Theme != "Nord" || cfg.AutoDetect || cfg.Dashboard.UsageMode != UsageModeUsed {
		t.Errorf("got %+v, %v", cfg, err)
	}
	if len(cfg.Accounts) != 2 || cfg.Accounts[0].ID != "a" || cfg.Accounts[0].Provider != "codex" || cfg.Accounts[0].ProviderPaths["config_dir"] != "/x" {
		t.Errorf("accounts = %+v", cfg.Accounts)
	}
	if want := []DashboardProviderConfig{{"a", true}, {"b", false}}; !reflect.DeepEqual(cfg.Dashboard.Providers, want) {
		t.Errorf("providers = %+v", cfg.Dashboard.Providers)
	}
	if cfg.Hidden("a") || !cfg.Hidden("b") || cfg.Hidden("c") {
		t.Error("the wrong accounts are hidden")
	}

	for given, want := range map[string]UIConfig{
		`{"ui":{"refresh_interval_seconds":0,"warn_threshold":0,"crit_threshold":-1}}`: {30, 0.2, 0.05},
		`{"ui":{"warn_threshold":1.5,"crit_threshold":2},"theme":""}`:                  {30, 1, 1},
	} {
		settings(t, given)
		if cfg, err := Load(); err != nil || cfg.UI != want || cfg.Theme != "Gruvbox" || cfg.Dashboard.UsageMode != UsageModeRemaining {
			t.Errorf("%s: %+v, %v", given, cfg, err)
		}
	}
}

func TestModify(t *testing.T) {
	// Settings are written through a chain of symlinks, keeping other changes.
	settings(t, `{"theme":"Nord","accounts":[{"id":"a","provider":"codex"}]}`)
	target := filepath.Join(t.TempDir(), "real.json")
	middle := filepath.Join(t.TempDir(), "middle.json")
	if err := errors.Join(os.Rename(Path(), target), os.Symlink(target, middle), os.Symlink(middle, Path())); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			if err := Modify(func(c *Config) { c.Dashboard.ProviderOrder = append(c.Dashboard.ProviderOrder, fmt.Sprint(i)) }); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	cfg, err := Load()
	if err != nil || len(cfg.Dashboard.ProviderOrder) != 20 || cfg.Theme != "Nord" || len(cfg.Accounts) != 1 {
		t.Errorf("got %+v, %v", cfg, err)
	}
	link, _ := os.Lstat(Path())
	info, _ := os.Stat(target)
	if link.Mode()&os.ModeSymlink == 0 || info.Mode().Perm() != 0o600 {
		t.Errorf("modes: %v, %v", link.Mode(), info.Mode())
	}

	// A file that can't be read isn't replaced.
	_ = os.Remove(target)
	if err := Modify(func(*Config) {}); err == nil {
		t.Error("wrote through a broken symlink")
	}
	settings(t, `{broken`)
	if err := Modify(func(*Config) {}); err == nil {
		t.Error("overwrote settings that can't be read")
	}
	t.Setenv("HOME", t.TempDir())
	if err := Modify(func(c *Config) { c.Theme = "Nord" }); err != nil {
		t.Errorf("first save: %v", err)
	}
}

func TestCredentials(t *testing.T) {
	settings(t, "{}")
	testutil.Write(t, `{"keys":{"old":"key"},"oauth":null}`, CredentialsPath())
	token := OAuthToken{AccessToken: "a", RefreshToken: "r", ExpiresAt: "2030-01-01T00:00:00Z", Scope: "s"}
	if err := errors.Join(SaveOAuthToken("x", token), SaveOAuthToken("y", token), DeleteOAuthToken("y"), DeleteOAuthToken("z")); err != nil {
		t.Fatal(err)
	}
	creds, err := LoadCredentials()
	if err != nil || !reflect.DeepEqual(creds.OAuth, map[string]OAuthToken{"x": token}) || !strings.Contains(string(creds.Keys), `"key"`) {
		t.Errorf("got %+v, %v", creds, err)
	}
	if info, _ := os.Stat(CredentialsPath()); info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", info.Mode())
	}
	_ = os.WriteFile(CredentialsPath(), []byte(`{broken`), 0o600)
	if err := SaveOAuthToken("x", token); err == nil {
		t.Error("overwrote sign-ins that can't be read")
	}
}

func TestReplaceOAuthToken(t *testing.T) {
	settings(t, "{}")
	old := OAuthToken{AccessToken: "a1", RefreshToken: "r1"}
	next := OAuthToken{AccessToken: "a2", RefreshToken: "r2"}
	if err := SaveOAuthToken("work", old); err != nil {
		t.Fatal(err)
	}
	got, replaced, err := ReplaceOAuthToken("work", old, next)
	if err != nil || !replaced || got != next {
		t.Fatalf("replace matching: %+v replaced=%v err=%v", got, replaced, err)
	}
	newer := OAuthToken{AccessToken: "login", RefreshToken: "r-new"}
	if err := SaveOAuthToken("work", newer); err != nil {
		t.Fatal(err)
	}
	got, replaced, err = ReplaceOAuthToken("work", old, next)
	if err != nil || replaced || got != newer {
		t.Fatalf("stale renew after login: %+v replaced=%v err=%v", got, replaced, err)
	}
	if err := DeleteOAuthToken("work"); err != nil {
		t.Fatal(err)
	}
	got, replaced, err = ReplaceOAuthToken("work", newer, next)
	if err != nil || replaced || got != (OAuthToken{}) {
		t.Fatalf("stale renew after logout: %+v replaced=%v err=%v", got, replaced, err)
	}
}

func TestStateDir(t *testing.T) {
	t.Setenv("HOME", "/home/me")
	for given, want := range map[string]string{"": "/home/me/.local/state/agentusage/snapshots.json", "/state": "/state/agentusage/snapshots.json"} {
		t.Setenv("XDG_STATE_HOME", given)
		if got := SnapshotsPath(); got != want {
			t.Errorf("XDG_STATE_HOME=%q: %s", given, got)
		}
	}
}
