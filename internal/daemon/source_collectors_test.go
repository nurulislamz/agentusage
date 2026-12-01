package daemon

import (
	"testing"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers"
	"github.com/nurulislamz/agentusage/internal/telemetry"
)

func TestBuildCollectors_ScopesConfiguredAccount(t *testing.T) {
	collectors, warnings := buildCollectors([]core.AccountConfig{
		{
			ID:       "codex-main",
			Provider: "codex",
			RuntimeHints: map[string]string{
				"sessions_dir": "/tmp/codex-main",
			},
		},
	})

	collector := findSourceCollector(t, collectors, "codex")
	if collector.AccountOverride != "codex-main" {
		t.Fatalf("account override = %q, want codex-main", collector.AccountOverride)
	}
	if got := collector.Options.Paths["account_id"]; got != "codex-main" {
		t.Fatalf("account_id option = %q, want codex-main", got)
	}
	if got := collector.Options.Paths["sessions_dir"]; got != "/tmp/codex-main" {
		t.Fatalf("sessions_dir = %q, want /tmp/codex-main", got)
	}
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none", warnings)
	}
}

func TestBuildCollectors_AmbiguousAccountsFallBackToSourceScope(t *testing.T) {
	collectors, warnings := buildCollectors([]core.AccountConfig{
		{ID: "codex-a", Provider: "codex"},
		{ID: "codex-b", Provider: "codex"},
	})

	collector := findSourceCollector(t, collectors, "codex")
	if collector.AccountOverride != "" {
		t.Fatalf("account override = %q, want empty", collector.AccountOverride)
	}
	if got := collector.Options.Paths["account_id"]; got != "" {
		t.Fatalf("account_id option = %q, want empty", got)
	}
	if len(warnings) != 1 {
		t.Fatalf("warnings len = %d, want 1", len(warnings))
	}
}

func TestBuildCollectors_PersistedBoxPathsStayAccountScoped(t *testing.T) {
	collectors, warnings := buildCollectors([]core.AccountConfig{
		{
			ID:       "codex-a",
			Provider: "codex",
			ProviderPaths: map[string]string{
				"sessions_dir": "/tmp/codex-a/sessions",
			},
		},
		{
			ID:       "codex-b",
			Provider: "codex",
			ProviderPaths: map[string]string{
				"sessions_dir": "/tmp/codex-b/sessions",
			},
		},
	})
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none for distinct box paths", warnings)
	}

	a := findSourceCollectorByAccount(t, collectors, "codex", "codex-a")
	b := findSourceCollectorByAccount(t, collectors, "codex", "codex-b")
	if got := a.Options.Paths["sessions_dir"]; got != "/tmp/codex-a/sessions" {
		t.Fatalf("codex-a sessions_dir = %q", got)
	}
	if got := b.Options.Paths["sessions_dir"]; got != "/tmp/codex-b/sessions" {
		t.Fatalf("codex-b sessions_dir = %q", got)
	}
	if a.Options.Paths["account_id"] != "codex-a" || b.Options.Paths["account_id"] != "codex-b" {
		t.Fatalf("account_id paths = %q / %q", a.Options.Paths["account_id"], b.Options.Paths["account_id"])
	}
}

func TestBuildCollectors_RuntimeHintLocatorsStayAccountScoped(t *testing.T) {
	// Legacy auto-detect only SetHint; Collect must still isolate boxes when
	// ResolveAccounts rehydrates RuntimeHints before persistence upgrades.
	collectors, warnings := buildCollectors([]core.AccountConfig{
		{
			ID:       "opencode-a",
			Provider: "opencode",
			RuntimeHints: map[string]string{
				"db_path": "/tmp/opencode-a/opencode.db",
			},
		},
		{
			ID:       "opencode-b",
			Provider: "opencode",
			RuntimeHints: map[string]string{
				"db_path": "/tmp/opencode-b/opencode.db",
			},
		},
	})
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none for distinct RuntimeHint db paths", warnings)
	}

	a := findSourceCollectorByAccount(t, collectors, "opencode", "opencode-a")
	b := findSourceCollectorByAccount(t, collectors, "opencode", "opencode-b")
	if got := a.Options.Paths["db_path"]; got != "/tmp/opencode-a/opencode.db" {
		t.Fatalf("opencode-a db_path = %q", got)
	}
	if got := b.Options.Paths["db_path"]; got != "/tmp/opencode-b/opencode.db" {
		t.Fatalf("opencode-b db_path = %q", got)
	}
}

func findSourceCollectorByAccount(t *testing.T, collectors []telemetry.Collector, name, accountID string) *telemetry.SourceCollector {
	t.Helper()
	for _, collector := range collectors {
		if collector.Name() != name {
			continue
		}
		sourceCollector, ok := collector.(*telemetry.SourceCollector)
		if !ok {
			continue
		}
		if sourceCollector.AccountOverride == accountID {
			return sourceCollector
		}
	}
	t.Fatalf("collector %q account %q not found", name, accountID)
	return nil
}

func TestResolveTelemetrySourceOptionsFromAccounts_UsesExplicitAccount(t *testing.T) {
	source, ok := providers.TelemetrySourceBySystem("codex")
	if !ok {
		t.Fatal("codex telemetry source not found")
	}

	options, accountID, warnings := resolveTelemetrySourceOptionsFromAccounts(source, []core.AccountConfig{
		{
			ID:       "codex-a",
			Provider: "codex",
			RuntimeHints: map[string]string{
				"sessions_dir": "/tmp/codex-a",
			},
		},
		{
			ID:       "codex-b",
			Provider: "codex",
			RuntimeHints: map[string]string{
				"sessions_dir": "/tmp/codex-b",
			},
		},
	}, "codex-b")

	if accountID != "codex-b" {
		t.Fatalf("account id = %q, want codex-b", accountID)
	}
	if got := options.Paths["sessions_dir"]; got != "/tmp/codex-b" {
		t.Fatalf("sessions_dir = %q, want /tmp/codex-b", got)
	}
	if got := options.Paths["account_id"]; got != "codex-b" {
		t.Fatalf("account_id option = %q, want codex-b", got)
	}
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none", warnings)
	}
}

func findSourceCollector(t *testing.T, collectors []telemetry.Collector, name string) *telemetry.SourceCollector {
	t.Helper()
	for _, collector := range collectors {
		if collector.Name() != name {
			continue
		}
		sourceCollector, ok := collector.(*telemetry.SourceCollector)
		if !ok {
			t.Fatalf("collector %q has type %T, want *telemetry.SourceCollector", name, collector)
		}
		return sourceCollector
	}
	t.Fatalf("collector %q not found", name)
	return nil
}

func TestResolveTelemetrySourceOptions_NilSource(t *testing.T) {
	opts, acct, warns := ResolveTelemetrySourceOptions(nil, "my-acct")
	if acct != "my-acct" || len(opts.Paths) != 0 || len(warns) != 0 {
		t.Errorf("expected empty opts for nil source, got opts=%+v, acct=%s, warns=%v", opts, acct, warns)
	}
}

func TestResolveTelemetrySourceOptions_LiveSource(t *testing.T) {
	source, ok := providers.TelemetrySourceBySystem("codex")
	if !ok {
		t.Fatal("codex source not found")
	}
	opts, _, _ := ResolveTelemetrySourceOptions(source, "")
	_ = opts
	opts2, acct2, _ := ResolveTelemetrySourceOptions(source, "explicit-account")
	if acct2 != "explicit-account" {
		t.Errorf("acct2 = %q, want explicit-account", acct2)
	}
	_ = opts2
}

func TestTelemetrySourceCount_And_Systems(t *testing.T) {
	count := telemetrySourceCount()
	if count <= 0 {
		t.Errorf("telemetrySourceCount = %d, want >0", count)
	}

	bySys := telemetrySourcesBySystem()
	if len(bySys) == 0 {
		t.Error("telemetrySourcesBySystem returned empty map")
	}
}

func TestTelemetryAccountsForSource_EdgeCases(t *testing.T) {
	// 1. Nil source
	if accts := telemetryAccountsForSource(nil, []core.AccountConfig{{ID: "a"}}); len(accts) != 0 {
		t.Errorf("telemetryAccountsForSource(nil) = %+v, want nil", accts)
	}

	// 2. Empty accounts
	source, _ := providers.TelemetrySourceBySystem("codex")
	if accts := telemetryAccountsForSource(source, nil); len(accts) != 0 {
		t.Errorf("telemetryAccountsForSource(empty) = %+v, want nil", accts)
	}
}
