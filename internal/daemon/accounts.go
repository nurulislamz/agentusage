package daemon

import (
	"log"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/detect"
)

func ResolveAccounts(cfg *config.Config) []core.AccountConfig {
	allAccounts := core.MergeAccounts(cfg.Accounts, cfg.AutoDetectedAccounts)

	if cfg.AutoDetect {
		result := detect.AutoDetect()

		manualIDs := make(map[string]bool, len(cfg.Accounts))
		for _, acct := range cfg.Accounts {
			manualIDs[acct.ID] = true
		}
		var autoDetected []core.AccountConfig
		for _, acct := range result.Accounts {
			if !manualIDs[acct.ID] {
				autoDetected = append(autoDetected, acct)
			}
		}

		if !sameAutoDetectedAccounts(cfg.AutoDetectedAccounts, autoDetected) {
			if err := config.SaveAutoDetected(autoDetected); err != nil {
				log.Printf("Warning: could not persist auto-detected accounts: %v", err)
			}
		}
		cfg.AutoDetectedAccounts = autoDetected

		allAccounts = core.MergeAccounts(cfg.Accounts, cfg.AutoDetectedAccounts)

		if core.DebugEnabled() {
			if len(result.Tools) > 0 || len(result.Accounts) > 0 {
				log.Print(result.Summary())
			}
		}
	}

	return ApplyCredentials(allAccounts)
}

func ApplyCredentials(accounts []core.AccountConfig) []core.AccountConfig {
	credResult := detect.Result{Accounts: accounts}
	detect.ApplyCredentials(&credResult)
	return credResult.Accounts
}

func sameAutoDetectedAccounts(a, b []core.AccountConfig) bool {
	if len(a) != len(b) {
		return false
	}
	keyOf := func(acc core.AccountConfig) string {
		return acc.ID + "|" + acc.Provider + "|" + acc.Auth + "|" + acc.APIKeyEnv +
			"|" + acc.BaseURL + "|" + acc.Binary
	}
	indexA := make(map[string]core.AccountConfig, len(a))
	for _, acc := range a {
		indexA[keyOf(acc)] = acc
	}
	for _, acc := range b {
		other, ok := indexA[keyOf(acc)]
		if !ok {
			return false
		}
		if !samePathMap(other.PathMap(), acc.PathMap()) {
			return false
		}
	}
	return true
}

func samePathMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func ResolveSocketPath() string {
	path, _ := ResolveSocketPathWithError()
	return path
}

func ResolveSocketPathWithError() (string, error) {
	if value := strings.TrimSpace(os.Getenv("AGENTUSAGE_TELEMETRY_SOCKET")); value != "" {
		return value, nil
	}
	return config.DefaultSocketPath()
}

func FilterAccountsByDashboard(
	accounts []core.AccountConfig,
	dashboardCfg config.DashboardConfig,
) []core.AccountConfig {
	if len(accounts) == 0 {
		return nil
	}

	enabledByAccountID := make(map[string]bool, len(dashboardCfg.Providers))
	for _, pref := range dashboardCfg.Providers {
		accountID := strings.TrimSpace(pref.AccountID)
		if accountID == "" {
			continue
		}
		enabledByAccountID[accountID] = pref.Enabled
	}

	filtered := make([]core.AccountConfig, 0, len(accounts))
	for _, acct := range accounts {
		accountID := strings.TrimSpace(acct.ID)
		if accountID == "" {
			continue
		}
		enabled, ok := enabledByAccountID[accountID]
		if ok && !enabled {
			continue
		}
		filtered = append(filtered, acct)
	}
	return filtered
}

func DisabledAccountsFromDashboard(dashboardCfg config.DashboardConfig) map[string]bool {
	disabled := make(map[string]bool, len(dashboardCfg.Providers))
	for _, pref := range dashboardCfg.Providers {
		accountID := strings.TrimSpace(pref.AccountID)
		if accountID == "" || pref.Enabled {
			continue
		}
		disabled[accountID] = true
	}
	return disabled
}

func DisabledAccountsFromConfig() map[string]bool {
	cfg, err := config.Load()
	if err != nil {
		return map[string]bool{}
	}
	return DisabledAccountsFromDashboard(cfg.Dashboard)
}

func resolveConfigAccounts(
	cfg *config.Config,
	resolver func(*config.Config) []core.AccountConfig,
) []core.AccountConfig {
	if cfg == nil {
		return nil
	}

	if cfg.AutoDetect && resolver != nil {
		accounts := resolver(cfg)
		return FilterAccountsByDashboard(accounts, cfg.Dashboard)
	}

	accounts := core.MergeAccounts(cfg.Accounts, cfg.AutoDetectedAccounts)
	accounts = FilterAccountsByDashboard(accounts, cfg.Dashboard)
	return ApplyCredentials(accounts)
}

var (
	loadAccountsFunc                    = LoadAccounts
	buildReadModelRequestFromConfigFunc = BuildReadModelRequestFromConfig
	disabledAccountsFromConfigFunc      = DisabledAccountsFromConfig
)

func LoadAccounts() ([]core.AccountConfig, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	return resolveConfigAccounts(&cfg, ResolveAccounts), nil
}

func BuildReadModelRequest(accounts []core.AccountConfig) ReadModelRequest {
	seen := make(map[string]bool, len(accounts))
	outAccounts := make([]ReadModelAccount, 0, len(accounts))
	for _, acct := range accounts {
		accountID := strings.TrimSpace(acct.ID)
		providerID := strings.TrimSpace(acct.Provider)
		if accountID == "" || providerID == "" || seen[accountID] {
			continue
		}
		seen[accountID] = true
		outAccounts = append(outAccounts, ReadModelAccount{
			AccountID:  accountID,
			ProviderID: providerID,
		})
	}
	return ReadModelRequest{Accounts: outAccounts}
}

func BuildReadModelRequestFromConfig() (ReadModelRequest, error) {
	cfg, err := config.Load()
	if err != nil {
		return ReadModelRequest{}, err
	}
	accounts := resolveConfigAccounts(&cfg, ResolveAccounts)
	return BuildReadModelRequest(accounts), nil
}

func ReadModelTemplatesFromRequest(
	req ReadModelRequest,
	disabledAccounts map[string]bool,
) map[string]core.UsageSnapshot {
	if disabledAccounts == nil {
		disabledAccounts = map[string]bool{}
	}
	accounts := make([]ReadModelAccount, 0, len(req.Accounts))
	seen := make(map[string]bool, len(req.Accounts))
	for _, account := range req.Accounts {
		accountID := strings.TrimSpace(account.AccountID)
		providerID := strings.TrimSpace(account.ProviderID)
		if disabledAccounts[accountID] {
			continue
		}
		if accountID == "" || providerID == "" || seen[accountID] {
			continue
		}
		seen[accountID] = true
		accounts = append(accounts, ReadModelAccount{AccountID: accountID, ProviderID: providerID})
	}
	sort.Slice(accounts, func(i, j int) bool { return accounts[i].AccountID < accounts[j].AccountID })

	out := make(map[string]core.UsageSnapshot, len(accounts))
	now := time.Now().UTC()
	for _, account := range accounts {
		out[account.AccountID] = core.UsageSnapshot{
			ProviderID:  account.ProviderID,
			AccountID:   account.ID(),
			Timestamp:   now,
			Status:      core.StatusUnknown,
			Metrics:     map[string]core.Metric{},
			Resets:      map[string]time.Time{},
			Attributes:  map[string]string{},
			Diagnostics: map[string]string{},
			Raw:         map[string]string{},
		}
	}
	return out
}

func (a ReadModelAccount) ID() string {
	return a.AccountID
}

func SnapshotsHaveUsableData(snaps map[string]core.UsageSnapshot) bool {
	for _, snap := range snaps {
		if snap.Status != core.StatusUnknown {
			return true
		}
		if len(snap.Metrics) > 0 || len(snap.Resets) > 0 {
			return true
		}
	}
	return false
}
