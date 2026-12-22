package opencode

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

// TestMain neutralizes the browser-session lookup for the whole package. Left at
// its default, Fetch reads the developer's real browser cookie store, and on
// macOS that blocks in a Keychain prompt no test binary can answer — the test
// hangs until the 10m timeout. It only passes in CI because there is no browser
// profile there. Tests that exercise console enrichment override this seam with
// a session of their own.
func TestMain(m *testing.M) {
	loadBrowserSession = func(context.Context, core.AccountConfig, cookieReader) (config.BrowserSession, bool, error) {
		return config.BrowserSession{}, false, nil
	}
	os.Exit(m.Run())
}

func zenModelsBody() string {
	return `{
		"object": "list",
		"data": [
			{"id": "minimax-m2.7", "object": "model", "created": 1, "owned_by": "opencode"},
			{"id": "kimi-k2.6",   "object": "model", "created": 1, "owned_by": "opencode"},
			{"id": "glm-5",       "object": "model", "created": 1, "owned_by": "opencode"}
		]
	}`
}

func startFakeZen(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	if status == 0 {
		status = http.StatusOK
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != modelsPath {
			http.NotFound(w, r)
			return
		}
		// Verify the request carries Bearer auth — the provider would lose its
		// reason for existing if it forgot to attach it.
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			http.Error(w, "missing bearer", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
}

func newAcct(t *testing.T, baseURL string) core.AccountConfig {
	t.Helper()
	t.Setenv("TEST_OPENCODE_KEY", "sk-zen-test-1234567890")
	return core.AccountConfig{
		ID:        "opencode",
		Provider:  "opencode",
		APIKeyEnv: "TEST_OPENCODE_KEY",
		BaseURL:   baseURL,
	}
}

func TestFetch_Success_AuthOKExposesModels(t *testing.T) {
	server := startFakeZen(t, http.StatusOK, zenModelsBody())
	defer server.Close()

	snap, err := New().Fetch(context.Background(), newAcct(t, server.URL))
	if err != nil {
		t.Fatalf("Fetch error: %v", err)
	}
	if snap.Status != core.StatusOK {
		t.Fatalf("status = %s (msg=%q), want OK", snap.Status, snap.Message)
	}
	if got := snap.Attributes["available_models_count"]; got != "3" {
		t.Errorf("available_models_count = %q, want 3", got)
	}
	if got := snap.Attributes["available_models"]; !strings.Contains(got, "minimax-m2.7") || !strings.Contains(got, "glm-5") {
		t.Errorf("available_models missing expected ids: %q", got)
	}
	if got := snap.Attributes["auth_scope"]; got != "zen" {
		t.Errorf("auth_scope = %q, want zen", got)
	}
	if !strings.Contains(snap.Message, "3") {
		t.Errorf("message should reference the model count: %q", snap.Message)
	}
}

func TestFetch_AuthRequired_NoKey(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	acct := core.AccountConfig{
		ID:        "opencode",
		Provider:  "opencode",
		APIKeyEnv: "TEST_OPENCODE_MISSING",
	}
	snap, err := New().Fetch(context.Background(), acct)
	if err != nil {
		t.Fatalf("Fetch error: %v", err)
	}
	if snap.Status != core.StatusAuth {
		t.Errorf("status = %s, want AUTH_REQUIRED", snap.Status)
	}
}

func TestFetch_AuthFailed_401(t *testing.T) {
	server := startFakeZen(t, http.StatusUnauthorized, `{"error":"unauthorized"}`)
	defer server.Close()

	snap, err := New().Fetch(context.Background(), newAcct(t, server.URL))
	if err != nil {
		t.Fatalf("Fetch error: %v", err)
	}
	if snap.Status != core.StatusAuth {
		t.Errorf("status = %s, want AUTH on 401", snap.Status)
	}
	if !strings.Contains(snap.Message, "401") {
		t.Errorf("message = %q, expected to mention 401", snap.Message)
	}
}

func TestFetch_RateLimited_429(t *testing.T) {
	server := startFakeZen(t, http.StatusTooManyRequests, `{}`)
	defer server.Close()

	snap, err := New().Fetch(context.Background(), newAcct(t, server.URL))
	if err != nil {
		t.Fatalf("Fetch error: %v", err)
	}
	if snap.Status != core.StatusLimited {
		t.Errorf("status = %s, want LIMITED on 429", snap.Status)
	}
}

func TestFetch_ConsoleEnrichmentAutoDiscoversWorkspaceID(t *testing.T) {
	origLoadStoredSession := loadStoredSession
	origNewConsoleClient := newConsoleClient
	t.Cleanup(func() {
		loadStoredSession = origLoadStoredSession
		newConsoleClient = origNewConsoleClient
	})

	// enrichFromConsole calls loadStoredSession (a pure credentials-file
	// read), not the now-unused loadBrowserSession var — stub the seam
	// that's actually on the call path.
	loadStoredSession = func(accountID string) (config.BrowserSession, bool, error) {
		return config.BrowserSession{
			Value:         "test-cookie-value",
			CookieName:    "auth",
			SourceBrowser: "firefox",
		}, true, nil
	}

	billing := loadFixture(t, "seroval_c83b78a61468.txt")
	var discoveredWorkspaceID string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == modelsPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(zenModelsBody()))
		case r.URL.Path == "/auth":
			http.Redirect(w, r, "/workspace/wrk_DISCOVERED", http.StatusFound)
		case r.URL.Path == "/_server":
			discoveredWorkspaceID = r.URL.Query().Get("args")
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write(billing)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	newConsoleClient = func(cookieValue, cookieName, workspaceID string) *ConsoleClient {
		client := NewConsoleClient(cookieValue, cookieName, workspaceID)
		client.baseURL = server.URL
		return client
	}

	acct := newAcct(t, server.URL)
	acct.BrowserCookie = &core.BrowserCookieRef{
		Domain:        ".opencode.ai",
		CookieName:    "auth",
		SourceBrowser: "firefox",
	}

	snap, err := New().Fetch(context.Background(), acct)
	if err != nil {
		t.Fatalf("Fetch error: %v", err)
	}
	if snap.Status != core.StatusOK {
		t.Fatalf("status = %s (msg=%q), want OK", snap.Status, snap.Message)
	}
	if got := snap.Attributes["auth_scope"]; got != "zen+console" {
		t.Fatalf("auth_scope = %q, want zen+console", got)
	}
	if _, ok := snap.Metrics["console_balance"]; !ok {
		t.Fatal("console_balance metric missing after workspace auto-discovery")
	}
	if strings.Contains(discoveredWorkspaceID, "wrk_DISCOVERED") == false {
		t.Fatalf("billing request args missing discovered workspace: %q", discoveredWorkspaceID)
	}
	if _, ok := snap.Diagnostics["opencode_console_workspace_error"]; ok {
		t.Fatalf("unexpected workspace discovery diagnostic: %+v", snap.Diagnostics)
	}
}

// TestFetch_BrowserSessionOnlyNoAPIKey_ConsoleFailureSurfacesAuthNotOK covers
// an account configured for browser-session auth only (no Zen API key) whose
// stored session is missing/expired: previously the Zen probe was skipped
// (no key to probe with) and enrichFromConsole's failure was silently
// swallowed, leaving snap.Status empty and shared.FinalizeStatus defaulting
// it to a false StatusOK. It must now surface the underlying auth-required
// status instead.
func TestFetch_BrowserSessionOnlyNoAPIKey_ConsoleFailureSurfacesAuthNotOK(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	origLoadStoredSession := loadStoredSession
	t.Cleanup(func() { loadStoredSession = origLoadStoredSession })

	loadStoredSession = func(accountID string) (config.BrowserSession, bool, error) {
		return config.BrowserSession{}, false, nil
	}

	acct := core.AccountConfig{
		ID:        "opencode-personal",
		Provider:  "opencode",
		APIKeyEnv: "TEST_OPENCODE_MISSING_FOR_BROWSER_ONLY",
		BrowserCookie: &core.BrowserCookieRef{
			Domain:        ".opencode.ai",
			CookieName:    "auth",
			SourceBrowser: "safari",
		},
	}

	snap, err := New().Fetch(context.Background(), acct)
	if err != nil {
		t.Fatalf("Fetch error: %v", err)
	}
	if snap.Status == core.StatusOK {
		t.Fatalf("status = OK, want a non-OK status — account has neither a valid API key nor a working browser session (msg=%q)", snap.Message)
	}
	if snap.Status != core.StatusAuth {
		t.Errorf("status = %s, want AUTH_REQUIRED", snap.Status)
	}
}

// TestFetch_ConsoleDoubleFailure_DoesNotFabricateZeroBalance covers the case
// where both the HTML usage-page scrape and the billing-RPC fallback fail
// (e.g. an expired session cookie). Previously both errors were discarded
// and a zero-valued billing struct was written into the snapshot as if it
// were real data ("$0.00 balance"). It must now surface the failure instead.
func TestFetch_ConsoleDoubleFailure_DoesNotFabricateZeroBalance(t *testing.T) {
	origLoadStoredSession := loadStoredSession
	origNewConsoleClient := newConsoleClient
	t.Cleanup(func() {
		loadStoredSession = origLoadStoredSession
		newConsoleClient = origNewConsoleClient
	})

	loadStoredSession = func(accountID string) (config.BrowserSession, bool, error) {
		return config.BrowserSession{
			Value:         "test-cookie-value",
			CookieName:    "auth",
			SourceBrowser: "firefox",
		}, true, nil
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Both the go-usage-page fetch and the billing RPC fallback come
		// back unauthorized, simulating an expired session cookie.
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer server.Close()

	newConsoleClient = func(cookieValue, cookieName, workspaceID string) *ConsoleClient {
		client := NewConsoleClient(cookieValue, cookieName, workspaceID)
		client.baseURL = server.URL
		return client
	}

	t.Setenv("HOME", t.TempDir())

	acct := core.AccountConfig{
		ID:        "opencode-personal",
		Provider:  "opencode",
		APIKeyEnv: "TEST_OPENCODE_MISSING_FOR_DOUBLE_FAILURE",
		BrowserCookie: &core.BrowserCookieRef{
			Domain:        ".opencode.ai",
			CookieName:    "auth",
			SourceBrowser: "firefox",
		},
	}
	acct.SetHint("opencode_workspace_id", "wrk_test")

	snap, err := New().Fetch(context.Background(), acct)
	if err != nil {
		t.Fatalf("Fetch error: %v", err)
	}
	if _, ok := snap.Metrics["console_balance"]; ok {
		t.Fatalf("console_balance metric present despite both page scrape and billing fallback failing: %+v", snap.Metrics["console_balance"])
	}
	if snap.Status == core.StatusOK {
		t.Fatalf("status = OK, want a non-OK status when console enrichment fully failed (msg=%q)", snap.Message)
	}
	if _, ok := snap.Diagnostics["opencode_console_auth_error"]; !ok {
		t.Errorf("expected opencode_console_auth_error diagnostic, got diagnostics=%+v", snap.Diagnostics)
	}
}

// These tests diagnose why the opencode dashboard numbers are "off by a
// little bit". The provider has two independent sources for the same
// metric keys:
//
//  1. The Zen go-usage API (API-key path) — exact float percents.
//  2. The console enrichment (browser-session path) — percentages scraped
//     from the Go usage page's embedded Seroval blob.
//
// enrichFromConsole runs second and OVERWRITES the API-key values with the
// scraped ones, so the dashboard shows the console's (rounded/staler)
// numbers instead of the API's exact ones. The tests below prove the
// overwrite and quantify the delta; they don't assert which source is
// "more correct" — that's a product decision.

// goUsageBody builds a Zen go-usage API response with the given percents.
func goUsageBody(rolling, weekly, monthly float64) string {
	return `{"usage":{` +
		`"rolling":{"percent":` + fmtFloat(rolling) + `,"status":"active","resetsAt":"2026-09-18T15:00:00Z"},` +
		`"weekly":{"percent":` + fmtFloat(weekly) + `,"status":"active","resetsAt":"2026-09-21T00:00:00Z"},` +
		`"monthly":{"percent":` + fmtFloat(monthly) + `,"resetsAt":"2026-09-24T00:00:00Z"}}}`
}

func fmtFloat(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// serovalSubscriptionBody builds a console page blob with slightly different
// percents (the "off by a little bit" readings).
func serovalSubscriptionBody(rolling, weekly, monthly float64) string {
	return `;0x000001a4;((self.$R=self.$R||{})["server-fn:3"]=[],($R=>$R[0]={` +
		`rollingUsage:$R[1]={usagePercent:` + fmtFloat(rolling) + `,resetInSec:10800,resetAt:$R[2]=new Date("2026-04-30T14:30:00.000Z")},` +
		`weeklyUsage:$R[3]={usagePercent:` + fmtFloat(weekly) + `,resetInSec:259200,resetAt:$R[4]=new Date("2026-05-01T00:00:00.000Z")},` +
		`monthlyUsage:$R[5]={usagePercent:` + fmtFloat(monthly) + `,resetInSec:600000,resetAt:$R[6]=new Date("2026-05-01T00:00:00.000Z")},` +
		`renewAt:$R[7]=new Date("2026-05-01T00:00:00.000Z")` +
		`})($R["server-fn:3"]))`
}

// runBothSources runs Fetch with a zen server serving goUsage percents and a
// console enrichment serving seroval percents, returning the final snapshot
// plus the exact values each source provided for comparison.
func runBothSources(t *testing.T, apiRolling, apiWeekly, apiMonthly, consoleRolling, consoleWeekly, consoleMonthly float64) (core.UsageSnapshot, map[string][2]float64) {
	t.Helper()

	apiPercents := map[string]float64{
		"rolling_usage":     apiRolling,
		"weekly_usage":      apiWeekly,
		"monthly_usage_pct": apiMonthly,
	}
	var hitRoutes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitRoutes = append(hitRoutes, r.URL.Path)
		switch {
		case r.URL.Path == modelsPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(zenModelsBody()))
		case r.URL.Path == goUsagePath:
			body := goUsageBody(apiRolling, apiWeekly, apiMonthly)
			t.Logf("serving goUsage: %s", body)
			var probe goUsageResponse
			if perr := json.Unmarshal([]byte(body), &probe); perr != nil {
				t.Logf("probe parse error: %v", perr)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		case r.URL.Path == "/auth":
			http.Redirect(w, r, "/workspace/wrk_TEST", http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/workspace/wrk_TEST/go"):
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html><script>self.$R=self.$R||[];" +
				serovalSubscriptionBody(consoleRolling, consoleWeekly, consoleMonthly) +
				"</script></html>"))
		case r.URL.Path == "/_server":
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write([]byte(serovalSubscriptionBody(consoleRolling, consoleWeekly, consoleMonthly)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	origLoadStoredSession := loadStoredSession
	origNewConsoleClient := newConsoleClient
	t.Cleanup(func() {
		loadStoredSession = origLoadStoredSession
		newConsoleClient = origNewConsoleClient
	})
	loadStoredSession = func(accountID string) (config.BrowserSession, bool, error) {
		return config.BrowserSession{Value: "test-cookie", CookieName: "auth", SourceBrowser: "firefox"}, true, nil
	}
	newConsoleClient = func(cookieValue, cookieName, workspaceID string) *ConsoleClient {
		client := NewConsoleClient(cookieValue, cookieName, workspaceID)
		client.baseURL = server.URL
		return client
	}

	acct := newAcct(t, server.URL)
	snap, err := New().Fetch(context.Background(), acct)
	if err != nil {
		t.Fatalf("Fetch error: %v", err)
	}
	t.Logf("routes hit: %v", hitRoutes)
	t.Logf("DIAG: status=%s msg=%q auth_scope=%q diagnostics=%v",
		snap.Status, snap.Message, snap.Attributes["auth_scope"], snap.Diagnostics)
	for k := range snap.Metrics {
		t.Logf("  metric present: %s", k)
	}
	deltas := map[string][2]float64{}
	for key, apiVal := range apiPercents {
		if m, ok := snap.Metrics[key]; ok && m.Used != nil {
			deltas[key] = [2]float64{apiVal, *m.Used}
		}
	}
	return snap, deltas
}

// TestDiagnostic_OpenCodeUsageSourceDisagreement proves the "off by a
// little bit" complaint: the dashboard value comes from the console page
// scrape, silently replacing the Zen API's exact reading, so the two
// sources disagree by a small delta. This test fails if the sources agree
// (nothing to diagnose) and reports the per-window delta otherwise.
func TestDiagnostic_OpenCodeUsageSourceDisagreement(t *testing.T) {
	const (
		apiRolling     = 13.37
		apiWeekly      = 51.02
		apiMonthly     = 70.55
		consoleRolling = 13.40 // page-scraped, rounded
		consoleWeekly  = 51.10
		consoleMonthly = 70.50
	)

	snap, deltas := runBothSources(t, apiRolling, apiWeekly, apiMonthly,
		consoleRolling, consoleWeekly, consoleMonthly)

	for key, pair := range deltas {
		apiVal, finalVal := pair[0], pair[1]
		delta := finalVal - apiVal
		if delta == 0 {
			continue
		}
		t.Logf("window %q: API said %.4f, dashboard shows %.4f (delta %.4f)", key, apiVal, finalVal, delta)
	}

	// The structural finding: the console scrape's reading wins over the
	// API's exact reading for every window it reports.
	for key, consoleVal := range map[string]float64{
		"rolling_usage":     consoleRolling,
		"weekly_usage":      consoleWeekly,
		"monthly_usage_pct": consoleMonthly,
	} {
		m, ok := snap.Metrics[key]
		if !ok || m.Used == nil {
			t.Errorf("metric %q missing after enrichment", key)
			continue
		}
		if *m.Used != consoleVal {
			t.Errorf("metric %q = %.4f, want the console reading %.4f (last writer wins)", key, *m.Used, consoleVal)
		}
		if *m.Used != deltas[key][0] {
			// The API value differed; this window IS subject to drift.
			t.Logf("DIAGNOSTIC: %q drifted by %.4f (API %.4f → shown %.4f)",
				key, *m.Used-deltas[key][0], deltas[key][0], *m.Used)
		}
	}
}
