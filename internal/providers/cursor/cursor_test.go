package cursor

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

func metricUsed(t *testing.T, snap core.UsageSnapshot, key string) float64 {
	t.Helper()
	m, ok := snap.Metrics[key]
	if !ok || m.Used == nil {
		t.Fatalf("metric %q missing or nil Used", key)
	}
	return *m.Used
}

func TestFetchUnsignedReportsAuth(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	snap, err := New().Fetch(context.Background(), core.AccountConfig{
		ID:            "cursor",
		Provider:      "cursor",
		ProviderPaths: map[string]string{"config_dir": filepath.Join(t.TempDir(), "missing")},
	})
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if snap.Status != core.StatusAuth {
		t.Fatalf("status = %q, want %q", snap.Status, core.StatusAuth)
	}
	if !strings.Contains(snap.Message, "Not signed in") {
		t.Fatalf("message = %q, want setup guidance", snap.Message)
	}
}

func TestHasChanged(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "cli-config.json")
	if err := os.WriteFile(cfgPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-10 * time.Second)
	future := time.Now().Add(10 * time.Second)
	acct := core.AccountConfig{ID: "cursor-test", Provider: "cursor", ProviderPaths: map[string]string{"config_dir": dir}}

	if changed, err := New().HasChanged(acct, past); err != nil || !changed {
		t.Fatalf("expected changed=true, got %v err=%v", changed, err)
	}
	if changed, err := New().HasChanged(acct, future); err != nil || changed {
		t.Fatalf("expected changed=false, got %v err=%v", changed, err)
	}
}

func TestHasChangedPollsAuthenticatedRemoteQuota(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	authDir := filepath.Join(home, ".agent-containers", "physics", ".config", "cursor")
	if err := os.MkdirAll(authDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(authDir, "auth.json"), []byte(`{"accessToken":"physics-jwt"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	acct := core.AccountConfig{ID: "cursor-physics", Provider: "cursor", ProviderPaths: map[string]string{"auth_file": filepath.Join(authDir, "auth.json")}}
	if changed, err := New().HasChanged(acct, time.Now().Add(time.Hour)); err != nil || !changed {
		t.Fatalf("HasChanged() = (%v, %v), want (true, nil)", changed, err)
	}
}

func TestFetchSignedInCLIConfigOnly(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "cli-config.json"), []byte(`{"model":{"displayName":"Composer"},"authInfo":{"email":"user@example.com"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	snap, err := New().Fetch(context.Background(), core.AccountConfig{
		ID:            "cursor-physics",
		Provider:      "cursor",
		ProviderPaths: map[string]string{"config_dir": dir},
	})
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if snap.Status != core.StatusOK {
		t.Fatalf("status = %q, want OK (%s)", snap.Status, snap.Message)
	}
	if snap.Attributes["model"] != "Composer" {
		t.Fatalf("model = %q, want Composer", snap.Attributes["model"])
	}
	if _, ok := snap.Metrics["plan_percent_used"]; ok {
		t.Fatal("cli-config-only account must not invent plan usage")
	}
}

func TestFetchLivePlanFillsAutoAndAPI(t *testing.T) {
	ts := startNestedPlanUsageServer(t)
	defer ts.Close()

	snap, err := New().Fetch(context.Background(), core.AccountConfig{
		ID:       "cursor",
		Provider: "cursor",
		Token:    "test-jwt",
		BaseURL:  ts.URL,
	})
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if got := metricUsed(t, snap, "plan_percent_used"); got != 7 {
		t.Fatalf("Included = %v, want 7", got)
	}
	if got := metricUsed(t, snap, "plan_auto_percent_used"); got != 6 {
		t.Fatalf("Auto = %v, want 6", got)
	}
	if got := metricUsed(t, snap, "plan_api_percent_used"); got != 29 {
		t.Fatalf("API = %v, want 29", got)
	}
	if snap.Attributes["plan_tier"] != "Pro" {
		t.Fatalf("plan_tier = %q, want Pro", snap.Attributes["plan_tier"])
	}
}

func TestFetchLivePlan_ReadsNestedPlanInfo(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/aiserver.v1.DashboardService/GetCurrentPeriodUsage":
			_, _ = w.Write([]byte(`{"planUsage":{"totalPercentUsed":12,"autoPercentUsed":10,"apiPercentUsed":20}}`))
		case "/aiserver.v1.DashboardService/GetPlanInfo":
			_, _ = w.Write([]byte(`{"planInfo":{"planName":"Pro","billingCycleEnd":"1798415085000"}}`))
		case "/aiserver.v1.DashboardService/GetHardLimit":
			_, _ = w.Write([]byte(`{"noUsageBasedAllowed":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	snap, err := New().Fetch(context.Background(), core.AccountConfig{
		ID:       "cursor-test",
		Provider: "cursor",
		Token:    "test-jwt",
		BaseURL:  ts.URL,
	})
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if snap.Attributes["plan_tier"] != "Pro" {
		t.Fatalf("plan_tier = %q, want Pro", snap.Attributes["plan_tier"])
	}
	if snap.Resets["plan_percent_used"].IsZero() {
		t.Fatal("expected billingCycleEnd reset from nested planInfo")
	}
}

func TestFetchLivePlan_UsesBoxAuthJSON(t *testing.T) {
	var gotAuth string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if r.URL.Path != "/aiserver.v1.DashboardService/GetCurrentPeriodUsage" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"billingCycleEnd": "1790685824000",
			"planUsage": {
				"autoPercentUsed": 0.56,
				"apiPercentUsed": 0,
				"totalPercentUsed": 0.5090909090909091
			}
		}`))
	}))
	defer ts.Close()

	home := t.TempDir()
	boxRoot := filepath.Join(home, ".agent-containers", "physics")
	configDir := filepath.Join(boxRoot, ".cursor")
	authDir := filepath.Join(boxRoot, ".config", "cursor")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(authDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "cli-config.json"), []byte(`{"authInfo":{"email":"physics.user@example.com"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(authDir, "auth.json"), []byte(`{"accessToken":"physics-box-jwt","refreshToken":"refresh"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	snap, err := New().Fetch(context.Background(), core.AccountConfig{
		ID:            "cursor-physics",
		Provider:      "cursor",
		BaseURL:       ts.URL,
		ProviderPaths: map[string]string{"config_dir": configDir},
	})
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if gotAuth != "Bearer physics-box-jwt" {
		t.Fatalf("Authorization = %q, want Bearer physics-box-jwt from auth.json", gotAuth)
	}
	if got := metricUsed(t, snap, "plan_percent_used"); math.Abs(got-0.5090909090909091) > 0.0001 {
		t.Fatalf("included = %v, want 0.509...", got)
	}
	if got := metricUsed(t, snap, "plan_auto_percent_used"); math.Abs(got-0.56) > 0.0001 {
		t.Fatalf("auto = %v, want 0.56", got)
	}
	if got := metricUsed(t, snap, "plan_api_percent_used"); got != 0 {
		t.Fatalf("api = %v, want 0", got)
	}
	reset, ok := snap.Resets["plan_percent_used"]
	if !ok || reset.IsZero() {
		t.Fatal("expected billing cycle reset on plan_percent_used")
	}
	wantReset := time.UnixMilli(1790685824000).UTC()
	if !reset.Equal(wantReset) {
		t.Fatalf("reset = %v, want %v", reset, wantReset)
	}
}

func TestFetchLivePlan_MonthlyHitWhenAutoOrAPIIs100(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/aiserver.v1.DashboardService/GetCurrentPeriodUsage" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"billingCycleEnd": "1790685824000",
			"planUsage": {
				"autoPercentUsed": 100,
				"apiPercentUsed": 12,
				"totalPercentUsed": 80
			}
		}`))
	}))
	defer ts.Close()

	snap, err := New().Fetch(context.Background(), core.AccountConfig{
		ID:      "cursor",
		Token:   "test-jwt",
		BaseURL: ts.URL,
	})
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if snap.Status != core.StatusLimited {
		t.Fatalf("status = %q, want LIMITED when auto is 100%%", snap.Status)
	}
	if !strings.Contains(strings.ToLower(snap.Message), "monthly") {
		t.Fatalf("message = %q, want monthly usage hit", snap.Message)
	}
}

func TestFetch_ExpiredSessionReportsAuth(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer ts.Close()

	snap, err := New().Fetch(context.Background(), core.AccountConfig{
		ID:      "cursor-nurulz",
		Token:   "expired-jwt",
		BaseURL: ts.URL,
	})
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if snap.Status != core.StatusAuth {
		t.Fatalf("status = %q, want AUTH", snap.Status)
	}
	if !strings.Contains(snap.Message, "agent-box nurulz login") {
		t.Fatalf("message = %q, want login command", snap.Message)
	}
}
