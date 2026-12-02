package daemon

import (
	"testing"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

func TestFilterAccountsByDashboard_DefaultEnabled(t *testing.T) {
	accounts := []core.AccountConfig{
		{ID: "openrouter", Provider: "openrouter"},
		{ID: "codex-cli", Provider: "codex"},
	}

	filtered := FilterAccountsByDashboard(accounts, config.DashboardConfig{})
	if len(filtered) != 2 {
		t.Fatalf("filtered len = %d, want 2", len(filtered))
	}
}

func TestFilterAccountsByDashboard_ExcludesDisabled(t *testing.T) {
	accounts := []core.AccountConfig{
		{ID: "openrouter", Provider: "openrouter"},
		{ID: "codex-cli", Provider: "codex"},
		{ID: "claude-code", Provider: "claude_code"},
	}

	filtered := FilterAccountsByDashboard(accounts, config.DashboardConfig{
		Providers: []config.DashboardProviderConfig{
			{AccountID: "codex-cli", Enabled: false},
			{AccountID: "openrouter", Enabled: true},
		},
	})

	if len(filtered) != 2 {
		t.Fatalf("filtered len = %d, want 2", len(filtered))
	}
	if filtered[0].ID != "openrouter" {
		t.Fatalf("filtered[0] = %q, want openrouter", filtered[0].ID)
	}
	if filtered[1].ID != "claude-code" {
		t.Fatalf("filtered[1] = %q, want claude-code", filtered[1].ID)
	}
}

func TestDisabledAccountsFromDashboard(t *testing.T) {
	disabled := DisabledAccountsFromDashboard(config.DashboardConfig{
		Providers: []config.DashboardProviderConfig{
			{AccountID: "openrouter", Enabled: true},
			{AccountID: "codex-cli", Enabled: false},
			{AccountID: "cursor-ide", Enabled: false},
		},
	})

	if len(disabled) != 2 {
		t.Fatalf("disabled len = %d, want 2", len(disabled))
	}
	if !disabled["codex-cli"] {
		t.Fatal("expected codex-cli to be disabled")
	}
	if !disabled["cursor-ide"] {
		t.Fatal("expected cursor-ide to be disabled")
	}
	if disabled["openrouter"] {
		t.Fatal("expected openrouter to be enabled")
	}
}

func TestResolveConfigAccounts_ColdStartUsesResolver(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.AutoDetect = true
	cfg.Accounts = nil
	cfg.AutoDetectedAccounts = nil

	called := false
	got := resolveConfigAccounts(&cfg, func(_ *config.Config) []core.AccountConfig {
		called = true
		return []core.AccountConfig{
			{ID: "ollama-local", Provider: "ollama"},
			{ID: "codex-cli", Provider: "codex"},
		}
	})

	if !called {
		t.Fatal("expected resolver to be called on cold start")
	}
	if len(got) != 2 {
		t.Fatalf("resolved accounts len = %d, want 2", len(got))
	}
	if got[0].ID != "ollama-local" || got[1].ID != "codex-cli" {
		t.Fatalf("resolved accounts = %+v, want [ollama-local codex-cli]", got)
	}
}

func TestResolveConfigAccounts_ColdStartRespectsDashboardDisabled(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.AutoDetect = true
	cfg.Dashboard = config.DashboardConfig{
		Providers: []config.DashboardProviderConfig{
			{AccountID: "codex-cli", Enabled: false},
		},
	}

	got := resolveConfigAccounts(&cfg, func(_ *config.Config) []core.AccountConfig {
		return []core.AccountConfig{
			{ID: "ollama-local", Provider: "ollama"},
			{ID: "codex-cli", Provider: "codex"},
		}
	})

	if len(got) != 1 {
		t.Fatalf("resolved accounts len = %d, want 1", len(got))
	}
	if got[0].ID != "ollama-local" {
		t.Fatalf("resolved account = %q, want ollama-local", got[0].ID)
	}
}

func TestResolveConfigAccounts_ReRunsResolverWhenAccountsExist(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.AutoDetect = true
	cfg.AutoDetectedAccounts = []core.AccountConfig{
		{ID: "ollama-local", Provider: "ollama"},
	}

	called := false
	got := resolveConfigAccounts(&cfg, func(_ *config.Config) []core.AccountConfig {
		called = true
		return []core.AccountConfig{
			{ID: "ollama-local", Provider: "ollama"},
			{ID: "copilot", Provider: "copilot"},
		}
	})

	if !called {
		t.Fatal("expected resolver to be called even when accounts already exist")
	}
	if len(got) != 2 {
		t.Fatalf("resolved accounts len = %d, want 2", len(got))
	}
}

func TestResolveConfigAccounts_SkipsResolverWhenAutoDetectFalse(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.AutoDetect = false
	cfg.Accounts = []core.AccountConfig{
		{ID: "openai", Provider: "openai"},
	}

	called := false
	got := resolveConfigAccounts(&cfg, func(_ *config.Config) []core.AccountConfig {
		called = true
		return []core.AccountConfig{
			{ID: "openai", Provider: "openai"},
			{ID: "copilot", Provider: "copilot"},
		}
	})

	if called {
		t.Fatal("resolver should not be called when AutoDetect is false")
	}
	// Must contain at least the manual account; ApplyCredentials may add more
	// from stored credentials on the host, so we only check the resolver wasn't called
	// and the manual account is present.
	found := false
	for _, acct := range got {
		if acct.ID == "openai" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("resolved accounts %v missing openai", got)
	}
}

func TestReadModelTemplatesFromRequest_ExcludesDisabledAccounts(t *testing.T) {
	templates := ReadModelTemplatesFromRequest(ReadModelRequest{
		Accounts: []ReadModelAccount{
			{AccountID: "openrouter", ProviderID: "openrouter"},
			{AccountID: "codex-cli", ProviderID: "codex"},
		},
	}, map[string]bool{"codex-cli": true})

	if len(templates) != 1 {
		t.Fatalf("templates len = %d, want 1", len(templates))
	}
	if _, ok := templates["codex-cli"]; ok {
		t.Fatal("did not expect codex-cli template")
	}
	if got, ok := templates["openrouter"]; !ok || got.ProviderID != "openrouter" {
		t.Fatalf("openrouter template missing or invalid: %+v", got)
	}
}

func TestBuildReadModelRequest_DedupsAndNormalizes(t *testing.T) {
	req := BuildReadModelRequest(
		[]core.AccountConfig{
			{ID: " codex-cli ", Provider: " codex "},
			{ID: "codex-cli", Provider: "openai"},
			{ID: "openrouter", Provider: "openrouter"},
			{ID: "", Provider: "openrouter"},
		},
		map[string]string{
			" Anthropic ": " Claude_Code ",
			"":            "openrouter",
			"openai":      "",
		},
		"7d",
	)

	if len(req.Accounts) != 2 {
		t.Fatalf("accounts len = %d, want 2", len(req.Accounts))
	}
	if req.Accounts[0].AccountID != "codex-cli" || req.Accounts[0].ProviderID != "codex" {
		t.Fatalf("first account = %+v, want codex-cli/codex", req.Accounts[0])
	}
	if req.Accounts[1].AccountID != "openrouter" || req.Accounts[1].ProviderID != "openrouter" {
		t.Fatalf("second account = %+v, want openrouter/openrouter", req.Accounts[1])
	}
	if len(req.ProviderLinks) != 1 {
		t.Fatalf("provider links len = %d, want 1", len(req.ProviderLinks))
	}
	if got := req.ProviderLinks["anthropic"]; got != "claude_code" {
		t.Fatalf("provider link anthropic = %q, want claude_code", got)
	}
}

func TestReadModelTemplatesFromRequest_SeedsAccounts(t *testing.T) {
	templates := ReadModelTemplatesFromRequest(ReadModelRequest{
		Accounts: []ReadModelAccount{
			{AccountID: "openrouter", ProviderID: "openrouter"},
			{AccountID: "openrouter", ProviderID: "openrouter"},
			{AccountID: "cursor-ide", ProviderID: "cursor"},
		},
	}, nil)

	if len(templates) != 2 {
		t.Fatalf("templates len = %d, want 2", len(templates))
	}
	if got := templates["openrouter"]; got.Status != core.StatusUnknown || got.Message != "" {
		t.Fatalf("openrouter template = %+v, want UNKNOWN with empty message", got)
	}
	if got := templates["cursor-ide"]; got.ProviderID != "cursor" || got.AccountID != "cursor-ide" {
		t.Fatalf("cursor template = %+v, want cursor/cursor-ide", got)
	}
}

func TestSnapshotsHaveUsableData(t *testing.T) {
	if SnapshotsHaveUsableData(nil) {
		t.Fatal("SnapshotsHaveUsableData(nil) = true, want false")
	}
	notReady := map[string]core.UsageSnapshot{
		"a": {
			Status:  core.StatusUnknown,
			Message: "Connecting to telemetry daemon...",
		},
	}
	if SnapshotsHaveUsableData(notReady) {
		t.Fatal("SnapshotsHaveUsableData(notReady) = true, want false")
	}
	ready := map[string]core.UsageSnapshot{
		"a": {
			Status: core.StatusUnknown,
			Metrics: map[string]core.Metric{
				"usage_daily": {Used: float64Ptr(1), Unit: "USD"},
			},
		},
	}
	if !SnapshotsHaveUsableData(ready) {
		t.Fatal("SnapshotsHaveUsableData(ready) = false, want true")
	}
}

func TestReadModelRequestKeyIncludesNormalizedTimeWindow(t *testing.T) {
	base := ReadModelRequest{
		Accounts: []ReadModelAccount{
			{AccountID: "openrouter", ProviderID: "openrouter"},
		},
	}

	key1d := ReadModelRequestKey(base)

	base.TimeWindow = core.TimeWindow30d
	keyExplicit30d := ReadModelRequestKey(base)
	if key1d != keyExplicit30d {
		t.Fatalf("empty and explicit 30d normalization mismatch: %q vs %q", key1d, keyExplicit30d)
	}

	base.TimeWindow = core.TimeWindow7d
	key7d := ReadModelRequestKey(base)
	if key7d == keyExplicit30d {
		t.Fatalf("expected different cache keys for different windows, both were %q", key7d)
	}
}

func TestEnrichAccountsFromLiveDetect_RestoresShadowedBoxLocators(t *testing.T) {
	// Path-less manual stub after SaveAccount shadows auto-detected codex-work.
	manual := []core.AccountConfig{{
		ID:       "codex-work",
		Provider: "codex",
		Auth:     "local",
	}}
	live := []core.AccountConfig{{
		ID:       "codex-work",
		Provider: "codex",
		Auth:     "local",
		Binary:   "/usr/bin/codex",
		ProviderPaths: map[string]string{
			"config_dir": "/home/u/.codex-containers/work/.codex",
		},
		RuntimeHints: map[string]string{
			"config_dir": "/home/u/.codex-containers/work/.codex",
			"auth_file":  "/home/u/.codex-containers/work/.codex/auth.json",
			"box_name":   "work",
		},
	}}

	got := enrichAccountsFromLiveDetect(manual, live)
	if len(got) != 1 {
		t.Fatalf("len = %d, want 1", len(got))
	}
	if got[0].Binary != "/usr/bin/codex" {
		t.Errorf("Binary = %q, want live binary", got[0].Binary)
	}
	if got[0].Path("config_dir", "") != "/home/u/.codex-containers/work/.codex" {
		t.Errorf("Path(config_dir) = %q, want box config_dir", got[0].Path("config_dir", ""))
	}
	if got[0].Hint("auth_file", "") != "/home/u/.codex-containers/work/.codex/auth.json" {
		t.Errorf("Hint(auth_file) = %q, want box auth_file", got[0].Hint("auth_file", ""))
	}
	// Manual must not be mutated in place via shared maps.
	if manual[0].Binary != "" || manual[0].Path("config_dir", "") != "" {
		t.Errorf("enrich mutated input manual account: %+v", manual[0])
	}
}

func TestEnrichAccountLocators_DoesNotOverrideExisting(t *testing.T) {
	dst := core.AccountConfig{
		ID:     "codex-work",
		Binary: "/custom/codex",
		ProviderPaths: map[string]string{
			"config_dir": "/custom/config",
		},
		RuntimeHints: map[string]string{
			"box_name": "custom",
		},
	}
	live := core.AccountConfig{
		Binary: "/usr/bin/codex",
		ProviderPaths: map[string]string{
			"config_dir": "/live/config",
			"auth_file":  "/live/auth.json",
		},
		RuntimeHints: map[string]string{
			"box_name": "live",
			"email":    "a@b.c",
		},
	}
	enrichAccountLocators(&dst, live)
	if dst.Binary != "/custom/codex" {
		t.Errorf("Binary overwritten: %q", dst.Binary)
	}
	if dst.Path("config_dir", "") != "/custom/config" {
		t.Errorf("config_dir overwritten: %q", dst.Path("config_dir", ""))
	}
	if dst.Hint("box_name", "") != "custom" {
		t.Errorf("box_name overwritten: %q", dst.Hint("box_name", ""))
	}
	if dst.Path("auth_file", "") != "/live/auth.json" {
		t.Errorf("missing auth_file not filled: %q", dst.Path("auth_file", ""))
	}
	if dst.Hint("email", "") != "a@b.c" {
		t.Errorf("missing email not filled: %q", dst.Hint("email", ""))
	}
}

func TestSameAutoDetectedAccounts_And_SamePathMap(t *testing.T) {
	a1 := []core.AccountConfig{
		{ID: "acc1", Provider: "prov1", Auth: "oauth", Paths: map[string]string{"p1": "/path1"}},
		{ID: "acc2", Provider: "prov2"},
	}
	a2 := []core.AccountConfig{
		{ID: "acc1", Provider: "prov1", Auth: "oauth", Paths: map[string]string{"p1": "/path1"}},
		{ID: "acc2", Provider: "prov2"},
	}
	a3 := []core.AccountConfig{
		{ID: "acc1", Provider: "prov1", Auth: "oauth", Paths: map[string]string{"p1": "/different"}},
		{ID: "acc2", Provider: "prov2"},
	}

	if !sameAutoDetectedAccounts(a1, a2) {
		t.Error("sameAutoDetectedAccounts(a1, a2) should be true")
	}
	if sameAutoDetectedAccounts(a1, a3) {
		t.Error("sameAutoDetectedAccounts(a1, a3) should be false")
	}
	if sameAutoDetectedAccounts(a1, a1[:1]) {
		t.Error("sameAutoDetectedAccounts with different length should be false")
	}

	// samePathMap
	if !samePathMap(nil, map[string]string{}) {
		t.Error("nil and empty path map should be equal")
	}
	if !samePathMap(map[string]string{"a": "1"}, map[string]string{"a": "1"}) {
		t.Error("identical path maps should be equal")
	}
	if samePathMap(map[string]string{"a": "1"}, map[string]string{"a": "2"}) {
		t.Error("different path maps should not be equal")
	}
}

func TestResolveSocketPath_EnvOverride(t *testing.T) {
	t.Setenv("AGENTUSAGE_TELEMETRY_SOCKET", "/tmp/custom_override.sock")
	if got := ResolveSocketPath(); got != "/tmp/custom_override.sock" {
		t.Errorf("ResolveSocketPath() = %q, want '/tmp/custom_override.sock'", got)
	}

	path, err := ResolveSocketPathWithError()
	if err != nil || path != "/tmp/custom_override.sock" {
		t.Errorf("ResolveSocketPathWithError() = %q, err = %v", path, err)
	}
}

func TestResolveSocketPath_Default(t *testing.T) {
	t.Setenv("AGENTUSAGE_TELEMETRY_SOCKET", "")
	path := ResolveSocketPath()
	if path == "" {
		t.Error("expected non-empty default socket path")
	}
}

func TestAccountsConfig_LoadAndBuild(t *testing.T) {
	// 1. DisabledAccountsFromConfig
	_ = DisabledAccountsFromConfig()

	// 2. LoadAccountsAndNorm
	accounts, norm, err := LoadAccountsAndNorm()
	if err != nil {
		t.Fatalf("LoadAccountsAndNorm error: %v", err)
	}
	_ = accounts
	_ = norm

	// 3. BuildReadModelRequestFromConfig
	req, err := BuildReadModelRequestFromConfig()
	if err != nil {
		t.Fatalf("BuildReadModelRequestFromConfig error: %v", err)
	}
	_ = req
}

func float64Ptr(v float64) *float64 { return &v }
