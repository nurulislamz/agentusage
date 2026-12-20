package core

import (
	"context"
	"testing"

	"github.com/nurulislamz/agentusage/internal/observability"
)

func TestTracef_And_DebugEnabled(t *testing.T) {
	// Calling DebugEnabled and Tracef should be safe
	_ = DebugEnabled()
	Tracef("trace message with arg %d", 123)

	// Test with observability enabled
	observability.ResetForTesting()
	defer observability.ResetForTesting()

	_ = observability.Init(context.Background(), observability.Config{
		Enabled:     true,
		Endpoint:    "http://127.0.0.1:4318",
		Insecure:    true,
		ServiceName: "agentusage-test",
	})
	Tracef("trace message to otel %s", "debug")
}

func TestSystemClock_Now(t *testing.T) {
	clock := SystemClock{}
	now := clock.Now()
	if now.IsZero() {
		t.Error("SystemClock.Now() returned zero time")
	}
}

func TestSortedCompactStrings_Cases(t *testing.T) {
	// 1. Nil / empty
	if got := SortedCompactStrings(nil); got != nil {
		t.Errorf("SortedCompactStrings(nil) = %v, want nil", got)
	}
	if got := SortedCompactStrings([]string{"", "  ", "\t"}); got != nil {
		t.Errorf("SortedCompactStrings(whitespace) = %v, want nil", got)
	}

	// 2. Deduplication and sorting
	input := []string{" beta ", "alpha", "beta", "  gamma  ", "alpha"}
	got := SortedCompactStrings(input)
	want := []string{"alpha", "beta", "gamma"}
	if len(got) != len(want) {
		t.Fatalf("SortedCompactStrings len = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestAccountConfig_PathsAndHints(t *testing.T) {
	acct := AccountConfig{
		ID:       "test-account",
		Provider: "test-provider",
		ProviderPaths: map[string]string{
			"primary_path": "/path/provider",
		},
		Paths: map[string]string{
			"legacy_path":  "/path/legacy",
			"primary_path": "/path/legacy_primary",
		},
		RuntimeHints: map[string]string{
			"hint_path": "/path/hint",
			"custom":    "val",
		},
	}

	// 1. Path priority: ProviderPaths > Paths > RuntimeHints > fallback
	if got := acct.Path("primary_path", "/fallback"); got != "/path/provider" {
		t.Errorf("Path(primary_path) = %q, want /path/provider", got)
	}
	if got := acct.Path("legacy_path", "/fallback"); got != "/path/legacy" {
		t.Errorf("Path(legacy_path) = %q, want /path/legacy", got)
	}
	if got := acct.Path("hint_path", "/fallback"); got != "/path/hint" {
		t.Errorf("Path(hint_path) = %q, want /path/hint", got)
	}
	if got := acct.Path("missing_path", "/fallback"); got != "/fallback" {
		t.Errorf("Path(missing_path) = %q, want /fallback", got)
	}
	if got := acct.Path("missing_path", ""); got != "" {
		t.Errorf("Path(missing_path with empty fallback) = %q, want empty", got)
	}

	// 2. SetPath
	var nilAcct *AccountConfig
	nilAcct.SetPath("k", "v") // safe no-op

	acct2 := AccountConfig{}
	acct2.SetPath("", "val")
	acct2.SetPath("key", "")
	if len(acct2.ProviderPaths) != 0 {
		t.Errorf("expected empty ProviderPaths, got %+v", acct2.ProviderPaths)
	}
	acct2.SetPath("data_dir", "/var/data")
	if acct2.ProviderPaths["data_dir"] != "/var/data" {
		t.Errorf("SetPath failed, got %q", acct2.ProviderPaths["data_dir"])
	}

	// 3. Hint and SetHint
	if got := acct.Hint("custom", "fallback"); got != "val" {
		t.Errorf("Hint(custom) = %q, want val", got)
	}
	if got := acct.Hint("missing", "fallback"); got != "fallback" {
		t.Errorf("Hint(missing) = %q, want fallback", got)
	}
	nilAcct.SetHint("k", "v")
	acct2.SetHint("session_id", "s123")
	if acct2.RuntimeHints["session_id"] != "s123" {
		t.Errorf("SetHint failed, got %q", acct2.RuntimeHints["session_id"])
	}

	// 4. PathMap
	emptyAcct := AccountConfig{}
	if got := emptyAcct.PathMap(); got != nil {
		t.Errorf("emptyAcct.PathMap() = %v, want nil", got)
	}
	pm := acct.PathMap()
	if pm["primary_path"] != "/path/provider" || pm["legacy_path"] != "/path/legacy" {
		t.Errorf("PathMap() = %+v", pm)
	}
}

func TestAccountConfig_ResolveAPIKey(t *testing.T) {
	// 1. Direct APIKey
	acct1 := AccountConfig{APIKey: "sk-direct"}
	if key := acct1.ResolveAPIKey(); key != "sk-direct" {
		t.Errorf("ResolveAPIKey = %q, want sk-direct", key)
	}

	// 2. Direct Token
	acct2 := AccountConfig{Token: "token-direct"}
	if key := acct2.ResolveAPIKey(); key != "token-direct" {
		t.Errorf("ResolveAPIKey = %q, want token-direct", key)
	}

	// 3. APIKeyEnv
	t.Setenv("TEST_CORE_API_KEY_ENV", "sk-from-env")
	acct3 := AccountConfig{APIKeyEnv: "TEST_CORE_API_KEY_ENV"}
	if key := acct3.ResolveAPIKey(); key != "sk-from-env" {
		t.Errorf("ResolveAPIKey = %q, want sk-from-env", key)
	}

	// 4. Fallback when env not set
	acct4 := AccountConfig{APIKeyEnv: "NONEXISTENT_CORE_ENV_VAR"}
	_ = acct4.ResolveAPIKey()
}

func TestUsageSnapshot_NewAuthSnapshot_And_MergeAccounts(t *testing.T) {
	// 1. NewAuthSnapshot
	authSnap := NewAuthSnapshot("claude_code", "acc-1", "Claude Code auth required")
	if authSnap.ProviderID != "claude_code" || authSnap.Status != StatusAuth {
		t.Errorf("NewAuthSnapshot = %+v", authSnap)
	}

	// 2. MergeAccounts
	manual := []AccountConfig{
		{ID: "openrouter-work", Provider: "openrouter"},
		{ID: "shared-id", Provider: "manual-prov"},
	}
	autodetect := []AccountConfig{
		{ID: "shared-id", Provider: "auto-prov"},
		{ID: "ollama-local", Provider: "ollama"},
	}
	merged := MergeAccounts(manual, autodetect)
	if len(merged) != 3 {
		t.Fatalf("MergeAccounts len = %d, want 3", len(merged))
	}
	if merged[0].ID != "openrouter-work" || merged[1].ID != "shared-id" || merged[2].ID != "ollama-local" {
		t.Errorf("merged = %+v", merged)
	}

	// 3. SetAttribute and SetDiagnostic
	snap := UsageSnapshot{}
	snap.SetAttribute("plan", "enterprise")
	snap.SetDiagnostic("rate_limit", "3000")
	if snap.Attributes["plan"] != "enterprise" || snap.Diagnostics["rate_limit"] != "3000" {
		t.Errorf("snap = %+v", snap)
	}
}

func TestUsageSnapshot_MetaValue(t *testing.T) {
	snap := UsageSnapshot{
		Attributes:  map[string]string{"attr_key": "attr_val"},
		Diagnostics: map[string]string{"diag_key": "diag_val"},
		Raw:         map[string]string{"raw_key": "raw_val"},
	}

	if got, ok := snap.MetaValue("attr_key"); !ok || got != "attr_val" {
		t.Errorf("MetaValue(attr_key) = %q, %v, want attr_val, true", got, ok)
	}
	if got, ok := snap.MetaValue("diag_key"); !ok || got != "diag_val" {
		t.Errorf("MetaValue(diag_key) = %q, %v, want diag_val, true", got, ok)
	}
	if got, ok := snap.MetaValue("raw_key"); !ok || got != "raw_val" {
		t.Errorf("MetaValue(raw_key) = %q, %v, want raw_val, true", got, ok)
	}
	if got, ok := snap.MetaValue("missing_key"); ok || got != "" {
		t.Errorf("MetaValue(missing_key) = %q, %v, want empty, false", got, ok)
	}
}
