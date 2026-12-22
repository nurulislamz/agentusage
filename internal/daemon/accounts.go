package daemon

import (
	"fmt"
	"log"
	"os"
	"slices"
	"strings"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/detect"
)

// ResolveAccounts lists the configured accounts plus, with auto-detection on,
// the ones found on this machine (saved to settings.json when they change),
// and fills in stored credentials.
func ResolveAccounts(cfg *config.Config) []core.AccountConfig {
	if cfg.AutoDetect {
		result := detect.AutoDetect()
		detected := slices.DeleteFunc(result.Accounts, func(found core.AccountConfig) bool {
			return slices.ContainsFunc(cfg.Accounts, func(manual core.AccountConfig) bool { return manual.ID == found.ID })
		})
		if !sameAccounts(cfg.AutoDetectedAccounts, detected) {
			if err := config.SaveAutoDetected(detected); err != nil {
				log.Printf("Warning: could not persist auto-detected accounts: %v", err)
			}
		}
		cfg.AutoDetectedAccounts = detected
		if core.DebugEnabled() {
			log.Printf("Auto-detected %d tool(s) and %d account(s)", len(result.Tools), len(detected))
		}
	}
	out := detect.Result{Accounts: core.MergeAccounts(cfg.Accounts, cfg.AutoDetectedAccounts)}
	detect.ApplyCredentials(&out)
	return out.Accounts
}

// sameAccounts compares the saved fields of two account lists in any order.
func sameAccounts(a, b []core.AccountConfig) bool {
	keys := func(accounts []core.AccountConfig) (out []string) {
		for _, acc := range accounts {
			paths := acc.PathMap() // fmt prints maps in key order
			out = append(out, fmt.Sprintf("%q %q %q %q %q %q %q", acc.ID, acc.Provider, acc.Auth, acc.APIKeyEnv, acc.BaseURL, acc.Binary, paths))
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(keys(a), keys(b))
}

func ResolveSocketPath() string {
	if value := strings.TrimSpace(os.Getenv("AGENTUSAGE_TELEMETRY_SOCKET")); value != "" {
		return value
	}
	path, _ := config.DefaultSocketPath()
	return path
}

// withoutHidden drops accounts the user hid from the dashboard.
func withoutHidden(accounts []core.AccountConfig, dashboard config.DashboardConfig) []core.AccountConfig {
	return slices.DeleteFunc(accounts, func(acct core.AccountConfig) bool {
		return acct.ID == "" || slices.ContainsFunc(dashboard.Providers, func(p config.DashboardProviderConfig) bool {
			return p.AccountID == acct.ID && !p.Enabled
		})
	})
}

// loadAccountsFunc lists the accounts to poll; tests replace it.
var loadAccountsFunc = func() ([]core.AccountConfig, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	return withoutHidden(ResolveAccounts(&cfg), cfg.Dashboard), nil
}

func SnapshotsHaveUsableData(snaps map[string]core.UsageSnapshot) bool {
	for _, snap := range snaps {
		if snap.Status != core.StatusUnknown || len(snap.Metrics) > 0 || len(snap.Resets) > 0 {
			return true
		}
	}
	return false
}
