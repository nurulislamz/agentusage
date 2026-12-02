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
	"github.com/nurulislamz/agentusage/internal/telemetry"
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

		// Only persist when the auto-detected set actually changed. Without
		// this guard we'd take saveMu and rewrite settings.json on every
		// poll cycle (~30s), even when nothing about the workstation has
		// moved.
		if !sameAutoDetectedAccounts(cfg.AutoDetectedAccounts, autoDetected) {
			if err := config.SaveAutoDetected(autoDetected); err != nil {
				log.Printf("Warning: could not persist auto-detected accounts: %v", err)
			}
		}
		cfg.AutoDetectedAccounts = autoDetected

		allAccounts = core.MergeAccounts(cfg.Accounts, cfg.AutoDetectedAccounts)
		// SaveAccount (and similar) can promote an auto-detected box ID into
		// Accounts as a path-less stub. That ID is then excluded from the
		// persisted auto set above, so RuntimeHints/ProviderPaths from live
		// detect would be dropped and Fetch would fall through to host
		// ~/.codex / host OAuth. Re-apply live locators onto matching IDs
		// without writing them back into settings.json.
		allAccounts = enrichAccountsFromLiveDetect(allAccounts, result.Accounts)

		if core.DebugEnabled() {
			if len(result.Tools) > 0 || len(result.Accounts) > 0 {
				log.Print(result.Summary())
			}
		}
	}

	return ApplyCredentials(allAccounts)
}

// enrichAccountsFromLiveDetect copies missing Binary/BaseURL/ProviderPaths/
// RuntimeHints from live AutoDetect onto accounts that share an ID. Used so
// manual stubs that shadowed an auto-detected box still resolve box locators
// for Fetch/Collect without persisting runtime-only hints.
func enrichAccountsFromLiveDetect(accounts, live []core.AccountConfig) []core.AccountConfig {
	if len(accounts) == 0 || len(live) == 0 {
		return accounts
	}
	liveByID := make(map[string]core.AccountConfig, len(live))
	for _, acct := range live {
		id := strings.TrimSpace(acct.ID)
		if id == "" {
			continue
		}
		liveByID[id] = acct
	}
	out := make([]core.AccountConfig, len(accounts))
	copy(out, accounts)
	for i := range out {
		src, ok := liveByID[strings.TrimSpace(out[i].ID)]
		if !ok {
			continue
		}
		enrichAccountLocators(&out[i], src)
	}
	return out
}

func enrichAccountLocators(dst *core.AccountConfig, live core.AccountConfig) {
	if dst == nil {
		return
	}
	if strings.TrimSpace(dst.Binary) == "" && strings.TrimSpace(live.Binary) != "" {
		dst.Binary = live.Binary
	}
	if strings.TrimSpace(dst.BaseURL) == "" && strings.TrimSpace(live.BaseURL) != "" {
		dst.BaseURL = live.BaseURL
	}
	for key, value := range live.PathMap() {
		if dst.Path(key, "") == "" {
			dst.SetPath(key, value)
		}
	}
	for key, value := range live.RuntimeHints {
		if dst.Hint(key, "") == "" {
			dst.SetHint(key, value)
		}
	}
}

func ApplyCredentials(accounts []core.AccountConfig) []core.AccountConfig {
	credResult := detect.Result{Accounts: accounts}
	detect.ApplyCredentials(&credResult)
	return credResult.Accounts
}

// sameAutoDetectedAccounts compares two slices of auto-detected accounts by
// the persisted-fields subset (ID, Provider, Auth, APIKeyEnv, BaseURL, Binary,
// ProviderPaths, Paths). Runtime-only fields (Token, RuntimeHints) are
// ignored — they change every run for sources like Cursor's vscdb token.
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

// samePathMap reports map-equality, treating nil and empty as equal.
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
	return telemetry.DefaultSocketPath()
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
	loadAccountsAndNormFunc             = LoadAccountsAndNorm
	buildReadModelRequestFromConfigFunc = BuildReadModelRequestFromConfig
	disabledAccountsFromConfigFunc      = DisabledAccountsFromConfig
)

func LoadAccountsAndNorm() ([]core.AccountConfig, core.ModelNormalizationConfig, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, core.DefaultModelNormalizationConfig(), err
	}
	accounts := resolveConfigAccounts(&cfg, ResolveAccounts)
	return accounts, core.NormalizeModelNormalizationConfig(cfg.ModelNormalization), nil
}

func BuildReadModelRequest(
	accounts []core.AccountConfig,
	providerLinks map[string]string,
	timeWindow core.TimeWindow,
) ReadModelRequest {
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
	links := make(map[string]string, len(providerLinks))
	for source, target := range providerLinks {
		source = strings.ToLower(strings.TrimSpace(source))
		target = strings.ToLower(strings.TrimSpace(target))
		if source != "" && target != "" {
			links[source] = target
		}
	}
	return ReadModelRequest{
		Accounts:      outAccounts,
		ProviderLinks: links,
		TimeWindow:    normalizeReadModelTimeWindow(timeWindow),
	}
}

func BuildReadModelRequestFromConfig() (ReadModelRequest, error) {
	cfg, err := config.Load()
	if err != nil {
		return ReadModelRequest{}, err
	}
	accounts := resolveConfigAccounts(&cfg, ResolveAccounts)
	return BuildReadModelRequest(accounts, cfg.Telemetry.ProviderLinks, core.ParseTimeWindow(cfg.Data.TimeWindow)), nil
}

func ReadModelRequestKey(req ReadModelRequest) string {
	accounts := make([]ReadModelAccount, 0, len(req.Accounts))
	seenAccounts := make(map[string]bool, len(req.Accounts))
	for _, account := range req.Accounts {
		accountID := strings.TrimSpace(account.AccountID)
		providerID := strings.TrimSpace(account.ProviderID)
		if accountID == "" || providerID == "" {
			continue
		}
		key := accountID + "|" + providerID
		if seenAccounts[key] {
			continue
		}
		seenAccounts[key] = true
		accounts = append(accounts, ReadModelAccount{
			AccountID:  accountID,
			ProviderID: providerID,
		})
	}
	sort.Slice(accounts, func(i, j int) bool {
		if accounts[i].AccountID != accounts[j].AccountID {
			return accounts[i].AccountID < accounts[j].AccountID
		}
		return accounts[i].ProviderID < accounts[j].ProviderID
	})

	linkKeys := make([]string, 0, len(req.ProviderLinks))
	for source, target := range req.ProviderLinks {
		source = strings.ToLower(strings.TrimSpace(source))
		target = strings.ToLower(strings.TrimSpace(target))
		if source == "" || target == "" {
			continue
		}
		linkKeys = append(linkKeys, source+"="+target)
	}
	linkKeys = core.SortedCompactStrings(linkKeys)

	var b strings.Builder
	b.Grow(128 + len(accounts)*32 + len(linkKeys)*24)
	b.WriteString("accounts:")
	for _, account := range accounts {
		b.WriteString(account.AccountID)
		b.WriteByte(':')
		b.WriteString(account.ProviderID)
		b.WriteByte(';')
	}
	b.WriteString("|links:")
	for _, key := range linkKeys {
		b.WriteString(key)
		b.WriteByte(';')
	}
	b.WriteString("|window:")
	b.WriteString(string(normalizeReadModelTimeWindow(req.TimeWindow)))
	return b.String()
}

func normalizeReadModelTimeWindow(timeWindow core.TimeWindow) core.TimeWindow {
	return core.ParseTimeWindow(strings.TrimSpace(string(timeWindow)))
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
			AccountID:   account.AccountID,
			Timestamp:   now,
			Status:      core.StatusUnknown,
			Metrics:     map[string]core.Metric{},
			Resets:      map[string]time.Time{},
			Attributes:  map[string]string{},
			Diagnostics: map[string]string{},
			Raw:         map[string]string{},
			DailySeries: map[string][]core.TimePoint{},
		}
	}
	return out
}

func SnapshotsHaveUsableData(snaps map[string]core.UsageSnapshot) bool {
	for _, snap := range snaps {
		if snap.Status != core.StatusUnknown {
			return true
		}
		if len(snap.Metrics) > 0 || len(snap.Resets) > 0 || len(snap.DailySeries) > 0 || len(snap.ModelUsage) > 0 {
			return true
		}
	}
	return false
}
