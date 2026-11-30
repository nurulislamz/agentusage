package daemon

import (
	"path/filepath"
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

func TestBuildCollectors_CursorBoxesGetDistinctStatusFiles(t *testing.T) {
	dir := t.TempDir()
	shared := filepath.Join(dir, "cursor-status.json")
	t.Setenv("AGENTUSAGE_CURSOR_STATUS_FILE", shared)

	collectors, warnings := buildCollectors([]core.AccountConfig{
		{ID: "cursor-nurulz", Provider: "cursor"},
		{ID: "cursor-physics", Provider: "cursor"},
	})
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none (distinct status files should not share a collector)", warnings)
	}

	nurulz := findSourceCollectorByAccount(t, collectors, "cursor", "cursor-nurulz")
	physics := findSourceCollectorByAccount(t, collectors, "cursor", "cursor-physics")
	if got := nurulz.Options.Paths["status_file"]; got != filepath.Join(dir, "cursor-nurulz-status.json") {
		t.Fatalf("nurulz status_file = %q, want per-box path", got)
	}
	if got := physics.Options.Paths["status_file"]; got != filepath.Join(dir, "cursor-physics-status.json") {
		t.Fatalf("physics status_file = %q, want per-box path", got)
	}
	if nurulz.Options.Paths["status_file"] == physics.Options.Paths["status_file"] {
		t.Fatal("cursor box collectors must not share status_file")
	}
	if nurulz.Options.Paths["status_file"] == shared || physics.Options.Paths["status_file"] == shared {
		t.Fatal("cursor box collectors must not use the shared cursor-status.json")
	}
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
