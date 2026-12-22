package shared

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

// ---------------------------------------------------------------------------
// CreateStandardRequest
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// ProcessStandardResponse
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// ApplyStandardRateLimits
// ---------------------------------------------------------------------------

func TestApplyStandardRateLimits_RPMAndTPM(t *testing.T) {
	resp := &http.Response{
		Header: http.Header{},
	}
	resp.Header.Set("x-ratelimit-limit-requests", "200")
	resp.Header.Set("x-ratelimit-remaining-requests", "150")
	resp.Header.Set("x-ratelimit-reset-requests", "30s")
	resp.Header.Set("x-ratelimit-limit-tokens", "40000")
	resp.Header.Set("x-ratelimit-remaining-tokens", "35000")
	resp.Header.Set("x-ratelimit-reset-tokens", "1m")

	snap := core.NewUsageSnapshot("test", "acct-1")
	ApplyStandardRateLimits(resp, &snap)

	rpm, ok := snap.Metrics["rpm"]
	if !ok {
		t.Fatal("missing rpm metric")
	}
	if rpm.Limit == nil || *rpm.Limit != 200 {
		t.Errorf("rpm.Limit = %v, want 200", rpm.Limit)
	}
	if rpm.Remaining == nil || *rpm.Remaining != 150 {
		t.Errorf("rpm.Remaining = %v, want 150", rpm.Remaining)
	}
	if rpm.Unit != "requests" {
		t.Errorf("rpm.Unit = %q, want %q", rpm.Unit, "requests")
	}
	if rpm.Window != "1m" {
		t.Errorf("rpm.Window = %q, want %q", rpm.Window, "1m")
	}

	tpm, ok := snap.Metrics["tpm"]
	if !ok {
		t.Fatal("missing tpm metric")
	}
	if tpm.Limit == nil || *tpm.Limit != 40000 {
		t.Errorf("tpm.Limit = %v, want 40000", tpm.Limit)
	}
	if tpm.Remaining == nil || *tpm.Remaining != 35000 {
		t.Errorf("tpm.Remaining = %v, want 35000", tpm.Remaining)
	}
	if tpm.Unit != "tokens" {
		t.Errorf("tpm.Unit = %q, want %q", tpm.Unit, "tokens")
	}

	if _, ok := snap.Resets["rpm_reset"]; !ok {
		t.Error("missing rpm_reset in Resets")
	}
	if _, ok := snap.Resets["tpm_reset"]; !ok {
		t.Error("missing tpm_reset in Resets")
	}
}

func TestApplyStandardRateLimits_MissingHeaders(t *testing.T) {
	resp := &http.Response{
		Header: http.Header{},
	}
	snap := core.NewUsageSnapshot("test", "acct-1")
	ApplyStandardRateLimits(resp, &snap)

	if len(snap.Metrics) != 0 {
		t.Errorf("expected no metrics with missing headers, got %d", len(snap.Metrics))
	}
}

func TestApplyStandardRateLimits_PartialHeaders(t *testing.T) {
	resp := &http.Response{
		Header: http.Header{},
	}
	resp.Header.Set("x-ratelimit-limit-requests", "100")
	// no remaining or reset for requests, no token headers at all

	snap := core.NewUsageSnapshot("test", "acct-1")
	ApplyStandardRateLimits(resp, &snap)

	rpm, ok := snap.Metrics["rpm"]
	if !ok {
		t.Fatal("expected rpm metric with at least limit header")
	}
	if rpm.Limit == nil || *rpm.Limit != 100 {
		t.Errorf("rpm.Limit = %v, want 100", rpm.Limit)
	}
	if rpm.Remaining != nil {
		t.Errorf("rpm.Remaining = %v, want nil", rpm.Remaining)
	}

	if _, ok := snap.Metrics["tpm"]; ok {
		t.Error("should not have tpm metric when no token headers present")
	}
}

// ---------------------------------------------------------------------------
// FinalizeStatus
// ---------------------------------------------------------------------------

func TestFinalizeStatus_EmptyStatus(t *testing.T) {
	snap := core.NewUsageSnapshot("test", "acct-1")
	FinalizeStatus(&snap)
	if snap.Status != core.StatusOK {
		t.Errorf("Status = %q, want %q", snap.Status, core.StatusOK)
	}
	if snap.Message != "OK" {
		t.Errorf("Message = %q, want %q", snap.Message, "OK")
	}
}

func TestFinalizeStatus_PreservedStatus(t *testing.T) {
	tests := []struct {
		name    string
		status  core.Status
		message string
	}{
		{"auth", core.StatusAuth, "check API key"},
		{"limited", core.StatusLimited, "rate limited"},
		{"error", core.StatusError, "something broke"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snap := core.NewUsageSnapshot("test", "acct-1")
			snap.Status = tt.status
			snap.Message = tt.message
			FinalizeStatus(&snap)
			if snap.Status != tt.status {
				t.Errorf("Status = %q, want %q", snap.Status, tt.status)
			}
			if snap.Message != tt.message {
				t.Errorf("Message = %q, want %q", snap.Message, tt.message)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// RequireAPIKey
// ---------------------------------------------------------------------------

func TestRequireAPIKey_KeyPresent(t *testing.T) {
	os.Setenv("TEST_REQUIRE_KEY", "sk-present")
	defer os.Unsetenv("TEST_REQUIRE_KEY")

	acct := core.AccountConfig{
		ID:        "acct-1",
		APIKeyEnv: "TEST_REQUIRE_KEY",
	}
	key, authSnap := RequireAPIKey(acct, "openai")
	if key != "sk-present" {
		t.Errorf("key = %q, want %q", key, "sk-present")
	}
	if authSnap != nil {
		t.Error("expected nil snapshot when key is present")
	}
}

func TestRequireAPIKey_KeyMissing(t *testing.T) {
	os.Unsetenv("TEST_REQUIRE_KEY_MISSING")

	acct := core.AccountConfig{
		ID:        "acct-1",
		APIKeyEnv: "TEST_REQUIRE_KEY_MISSING",
	}
	key, authSnap := RequireAPIKey(acct, "openai")
	if key != "" {
		t.Errorf("key = %q, want empty", key)
	}
	if authSnap == nil {
		t.Fatal("expected auth snapshot when key is missing")
	}
	if authSnap.Status != core.StatusAuth {
		t.Errorf("Status = %q, want %q", authSnap.Status, core.StatusAuth)
	}
	if authSnap.ProviderID != "openai" {
		t.Errorf("ProviderID = %q, want %q", authSnap.ProviderID, "openai")
	}
	if authSnap.AccountID != "acct-1" {
		t.Errorf("AccountID = %q, want %q", authSnap.AccountID, "acct-1")
	}
}

func TestRequireAPIKey_TokenTakesPrecedence(t *testing.T) {
	os.Setenv("TEST_REQUIRE_KEY_ENV", "env-key")
	defer os.Unsetenv("TEST_REQUIRE_KEY_ENV")

	acct := core.AccountConfig{
		ID:        "acct-1",
		APIKeyEnv: "TEST_REQUIRE_KEY_ENV",
		Token:     "runtime-token",
	}
	key, authSnap := RequireAPIKey(acct, "openai")
	if key != "runtime-token" {
		t.Errorf("key = %q, want %q (Token should take precedence)", key, "runtime-token")
	}
	if authSnap != nil {
		t.Error("expected nil snapshot when token is present")
	}
}

// ---------------------------------------------------------------------------
// ResolveBaseURL
// ---------------------------------------------------------------------------

func TestResolveBaseURL(t *testing.T) {
	tests := []struct {
		name       string
		acctURL    string
		defaultURL string
		want       string
	}{
		{"account URL takes precedence", "https://custom.api.com", "https://default.api.com", "https://custom.api.com"},
		{"default used as fallback", "", "https://default.api.com", "https://default.api.com"},
		{"both empty", "", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			acct := core.AccountConfig{BaseURL: tt.acctURL}
			got := ResolveBaseURL(acct, tt.defaultURL)
			if got != tt.want {
				t.Errorf("ResolveBaseURL() = %q, want %q", got, tt.want)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// FetchJSON
// ---------------------------------------------------------------------------

func TestFetchJSON_SuccessfulDecode(t *testing.T) {
	type testPayload struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer sk-test" {
			t.Errorf("Authorization = %q, want %q", got, "Bearer sk-test")
		}
		w.Header().Set("X-Custom-Header", "custom-value")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(testPayload{Name: "test", Count: 42})
	}))
	defer server.Close()

	var out testPayload
	status, headers, err := FetchJSON(context.Background(), server.URL, "sk-test", &out, server.Client())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if status != http.StatusOK {
		t.Errorf("status = %d, want %d", status, http.StatusOK)
	}
	if out.Name != "test" || out.Count != 42 {
		t.Errorf("decoded = %+v, want {Name:test Count:42}", out)
	}
	if headers.Get("X-Custom-Header") != "custom-value" {
		t.Errorf("header X-Custom-Header = %q, want %q", headers.Get("X-Custom-Header"), "custom-value")
	}
}

func TestFetchJSON_NonOKStatus(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
	}{
		{"401 Unauthorized", http.StatusUnauthorized},
		{"403 Forbidden", http.StatusForbidden},
		{"429 Rate Limited", http.StatusTooManyRequests},
		{"500 Internal Error", http.StatusInternalServerError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.statusCode)
				w.Write([]byte(`{"error": "test"}`))
			}))
			defer server.Close()

			var out map[string]string
			status, headers, err := FetchJSON(context.Background(), server.URL, "sk-test", &out, server.Client())
			if err == nil {
				t.Fatal("expected error for non-200 status")
			}
			if status != tt.statusCode {
				t.Errorf("status = %d, want %d", status, tt.statusCode)
			}
			if headers == nil {
				t.Error("expected headers even on error")
			}
		})
	}
}

func TestFetchJSON_InvalidJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`not-valid-json`))
	}))
	defer server.Close()

	var out map[string]string
	_, _, err := FetchJSON(context.Background(), server.URL, "sk-test", &out, server.Client())
	if err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

func TestFetchJSON_NilClient(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"ok": true}`))
	}))
	defer server.Close()

	var out map[string]bool
	status, _, err := FetchJSON(context.Background(), server.URL, "sk-test", &out, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if status != http.StatusOK {
		t.Errorf("status = %d, want %d", status, http.StatusOK)
	}
	if !out["ok"] {
		t.Error("expected ok=true in decoded output")
	}
}

func TestFetchJSON_NilOut(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"data": "ignored"}`))
	}))
	defer server.Close()

	status, _, err := FetchJSON(context.Background(), server.URL, "sk-test", nil, server.Client())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if status != http.StatusOK {
		t.Errorf("status = %d, want %d", status, http.StatusOK)
	}
}

// ---------------------------------------------------------------------------
// ProbeRateLimits
// ---------------------------------------------------------------------------

func TestProbeRateLimits_200WithHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer sk-probe" {
			t.Errorf("Authorization = %q, want %q", got, "Bearer sk-probe")
		}
		w.Header().Set("x-ratelimit-limit-requests", "500")
		w.Header().Set("x-ratelimit-remaining-requests", "499")
		w.Header().Set("x-ratelimit-limit-tokens", "100000")
		w.Header().Set("x-ratelimit-remaining-tokens", "99000")
		w.Header().Set("X-Request-Id", "req-abc")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"id": "model-1"}`))
	}))
	defer server.Close()

	snap := core.NewUsageSnapshot("test-provider", "acct-1")
	err := ProbeRateLimits(context.Background(), server.URL, "sk-probe", &snap, server.Client())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Status should not be set (caller uses FinalizeStatus later)
	if snap.Status == core.StatusAuth || snap.Status == core.StatusLimited {
		t.Errorf("Status = %q, expected empty for 200", snap.Status)
	}

	// Raw should contain redacted headers
	if _, ok := snap.Raw["X-Request-Id"]; !ok {
		t.Error("expected X-Request-Id in Raw")
	}

	// Rate limits should be parsed
	rpm, ok := snap.Metrics["rpm"]
	if !ok {
		t.Fatal("missing rpm metric")
	}
	if rpm.Limit == nil || *rpm.Limit != 500 {
		t.Errorf("rpm.Limit = %v, want 500", rpm.Limit)
	}
	if rpm.Remaining == nil || *rpm.Remaining != 499 {
		t.Errorf("rpm.Remaining = %v, want 499", rpm.Remaining)
	}

	tpm, ok := snap.Metrics["tpm"]
	if !ok {
		t.Fatal("missing tpm metric")
	}
	if tpm.Limit == nil || *tpm.Limit != 100000 {
		t.Errorf("tpm.Limit = %v, want 100000", tpm.Limit)
	}
	if tpm.Remaining == nil || *tpm.Remaining != 99000 {
		t.Errorf("tpm.Remaining = %v, want 99000", tpm.Remaining)
	}
}

func TestProbeRateLimits_401AuthError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error": "invalid key"}`))
	}))
	defer server.Close()

	snap := core.NewUsageSnapshot("test-provider", "acct-1")
	err := ProbeRateLimits(context.Background(), server.URL, "bad-key", &snap, server.Client())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if snap.Status != core.StatusAuth {
		t.Errorf("Status = %q, want %q", snap.Status, core.StatusAuth)
	}

	// Rate limits should NOT be parsed on auth error (early return)
	if len(snap.Metrics) != 0 {
		t.Errorf("expected no metrics on auth error, got %d", len(snap.Metrics))
	}
}

func TestProbeRateLimits_403Forbidden(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"error": "forbidden"}`))
	}))
	defer server.Close()

	snap := core.NewUsageSnapshot("test-provider", "acct-1")
	err := ProbeRateLimits(context.Background(), server.URL, "bad-key", &snap, server.Client())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if snap.Status != core.StatusAuth {
		t.Errorf("Status = %q, want %q", snap.Status, core.StatusAuth)
	}
}

func TestProbeRateLimits_429RateLimit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-ratelimit-limit-requests", "200")
		w.Header().Set("x-ratelimit-remaining-requests", "0")
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"error": "rate limited"}`))
	}))
	defer server.Close()

	snap := core.NewUsageSnapshot("test-provider", "acct-1")
	err := ProbeRateLimits(context.Background(), server.URL, "sk-test", &snap, server.Client())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if snap.Status != core.StatusLimited {
		t.Errorf("Status = %q, want %q", snap.Status, core.StatusLimited)
	}
	if snap.Raw["retry_after"] != "30" {
		t.Errorf("retry_after = %q, want %q", snap.Raw["retry_after"], "30")
	}
	// Rate limits should still be parsed on 429 (not an auth error)
	if _, ok := snap.Metrics["rpm"]; !ok {
		t.Error("expected rpm metric to be parsed on 429")
	}
}

func TestProbeRateLimits_NilClient(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-ratelimit-limit-requests", "100")
		w.Header().Set("x-ratelimit-remaining-requests", "99")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{}`))
	}))
	defer server.Close()

	snap := core.NewUsageSnapshot("test-provider", "acct-1")
	err := ProbeRateLimits(context.Background(), server.URL, "sk-test", &snap, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := snap.Metrics["rpm"]; !ok {
		t.Error("expected rpm metric when using nil client")
	}
}

func TestProbeRateLimits_RequestError(t *testing.T) {
	snap := core.NewUsageSnapshot("test-provider", "acct-1")
	err := ProbeRateLimits(context.Background(), "http://127.0.0.1:0/unreachable", "sk-test", &snap, nil)
	if err == nil {
		t.Error("expected error for unreachable server")
	}
}

func TestFetchJSON_ResponseSizeLimit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		// Write more than maxResponseBytes (8 MiB)
		buf := make([]byte, 1<<20) // 1 MiB chunk
		for i := 0; i < 9; i++ {
			_, _ = w.Write(buf)
		}
	}))
	defer server.Close()

	var out map[string]any
	status, _, err := FetchJSON(context.Background(), server.URL, "sk-test", &out, server.Client())
	if status != http.StatusOK {
		t.Errorf("status = %d, want 200", status)
	}
	// Parsing will fail because 8 MiB was truncated from the stream of zeroes, but read itself didn't consume 9+ MiB unbounded
	if err == nil {
		t.Error("expected parse error on truncated stream")
	}
}

// ---------------------------------------------------------------------------
// AnyPathModifiedAfter & ApplyStatusFromCode
// ---------------------------------------------------------------------------

func TestAnyPathModifiedAfter(t *testing.T) {
	tmpDir := t.TempDir()
	file1 := filepath.Join(tmpDir, "file1.txt")
	if err := os.WriteFile(file1, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	past := now.Add(-1 * time.Hour)
	future := now.Add(1 * time.Hour)

	if !AnyPathModifiedAfter([]string{file1}, past) {
		t.Errorf("expected true when file modified after past time")
	}
	if AnyPathModifiedAfter([]string{file1}, future) {
		t.Errorf("expected false when file modified before future time")
	}
	if AnyPathModifiedAfter([]string{"", filepath.Join(tmpDir, "nonexistent")}, past) {
		t.Errorf("expected false for empty/nonexistent paths")
	}
}

func TestApplyStatusFromCode_CustomKeyHint(t *testing.T) {
	snap := core.NewUsageSnapshot("provider", "acct-1")
	ApplyStatusFromCode(http.StatusUnauthorized, &snap, "CUSTOM_ENV_KEY")
	if snap.Status != core.StatusAuth {
		t.Errorf("Status = %v, want StatusAuth", snap.Status)
	}
	if snap.Message != "HTTP 401 – check CUSTOM_ENV_KEY" {
		t.Errorf("Message = %q, want 'HTTP 401 – check CUSTOM_ENV_KEY'", snap.Message)
	}

	// 500 status code should not change snap
	snap2 := core.NewUsageSnapshot("provider", "acct-2")
	ApplyStatusFromCode(http.StatusInternalServerError, &snap2, "CUSTOM_ENV_KEY")
	if snap2.Status != "" {
		t.Errorf("Status = %v, want empty for 500", snap2.Status)
	}
}

func TestSanitizeMetricName(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"gemini-5h", "gemini_5h"},
		{"  Claude 3.7 Sonnet Weekly!  ", "claude_3_7_sonnet_weekly"},
		{"___leading_and_trailing___", "leading_and_trailing"},
		{"3P-WEEKLY", "3p_weekly"},
		{"alpha--beta__gamma", "alpha_beta_gamma"},
		{"", ""},
		{"--", ""},
	}
	for _, tc := range tests {
		got := SanitizeMetricName(tc.input)
		if got != tc.want {
			t.Errorf("SanitizeMetricName(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestNewBase_AppliesAPIKeyAuthDefaults(t *testing.T) {
	base := NewBase(core.ProviderSpec{
		ID: "sample",
		Info: core.ProviderInfo{
			Name:   "Sample",
			DocURL: "https://example.com/docs",
		},
		Auth: core.ProviderAuthSpec{
			Type:      core.ProviderAuthTypeAPIKey,
			APIKeyEnv: "SAMPLE_API_KEY",
		},
	})

	spec := base.Spec()
	if spec.Setup.DocsURL != "https://example.com/docs" {
		t.Fatalf("setup docs = %q, want %q", spec.Setup.DocsURL, "https://example.com/docs")
	}
	// Auth metadata lives in Spec().Auth, not in DashboardWidget.
	if got := spec.Auth.APIKeyEnv; got != "SAMPLE_API_KEY" {
		t.Fatalf("spec auth APIKeyEnv = %q, want %q", got, "SAMPLE_API_KEY")
	}
}

func TestNewBase_DefaultsAndNormalization(t *testing.T) {
	tests := []struct {
		name        string
		spec        core.ProviderSpec
		wantID      string
		wantName    string
		wantDocsURL string
	}{
		{
			name:        "empty spec gets unknown id and defaults",
			spec:        core.ProviderSpec{},
			wantID:      "unknown",
			wantName:    "unknown",
			wantDocsURL: "",
		},
		{
			name: "spec with id only sets name to id",
			spec: core.ProviderSpec{
				ID: "custom-id",
			},
			wantID:      "custom-id",
			wantName:    "custom-id",
			wantDocsURL: "",
		},
		{
			name: "spec with info doc url populates setup docs url when empty",
			spec: core.ProviderSpec{
				ID: "test-prov",
				Info: core.ProviderInfo{
					Name:   "Test Provider",
					DocURL: "https://example.com/info-doc",
				},
			},
			wantID:      "test-prov",
			wantName:    "Test Provider",
			wantDocsURL: "https://example.com/info-doc",
		},
		{
			name: "explicit setup docs url takes precedence over info doc url",
			spec: core.ProviderSpec{
				ID: "test-prov",
				Info: core.ProviderInfo{
					Name:   "Test Provider",
					DocURL: "https://example.com/info-doc",
				},
				Setup: core.ProviderSetupSpec{
					DocsURL: "https://example.com/setup-doc",
				},
			},
			wantID:      "test-prov",
			wantName:    "Test Provider",
			wantDocsURL: "https://example.com/setup-doc",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := NewBase(tt.spec)
			if got := b.ID(); got != tt.wantID {
				t.Errorf("ID() = %q, want %q", got, tt.wantID)
			}
			if got := b.Describe().Name; got != tt.wantName {
				t.Errorf("Describe().Name = %q, want %q", got, tt.wantName)
			}
			if got := b.Spec().Setup.DocsURL; got != tt.wantDocsURL {
				t.Errorf("Spec().Setup.DocsURL = %q, want %q", got, tt.wantDocsURL)
			}
		})
	}
}

func TestBase_Client(t *testing.T) {
	// 1. Default client when HTTPClient is nil
	bDefault := Base{}
	clientDefault := bDefault.Client()
	if clientDefault == nil {
		t.Fatal("Client() returned nil for default Base")
	}
	if clientDefault.Timeout != 30*time.Second {
		t.Errorf("default client timeout = %v, want %v", clientDefault.Timeout, 30*time.Second)
	}

	// 2. Custom client when explicitly set
	customClient := &http.Client{Timeout: 5 * time.Second}
	bCustom := Base{HTTPClient: customClient}
	if got := bCustom.Client(); got != customClient {
		t.Errorf("Client() = %v, want custom client %v", got, customClient)
	}
}

func TestBase_Concurrency(t *testing.T) {
	b := NewBase(core.ProviderSpec{
		ID: "concurrent-prov",
		Info: core.ProviderInfo{
			Name:   "Concurrent",
			DocURL: "https://example.com",
		},
		Dashboard: Dashboard([]string{"quota"}, nil),
	})

	done := make(chan bool)
	for i := 0; i < 10; i++ {
		go func() {
			_ = b.ID()
			_ = b.Describe()
			_ = b.Spec()
			_ = b.Client()
			_ = b.DashboardWidget()
			done <- true
		}()
	}

	for i := 0; i < 10; i++ {
		<-done
	}
}

func TestBase_DashboardWidget(t *testing.T) {
	if NewBase(core.ProviderSpec{ID: "test"}).DashboardWidget().IsZero() {
		t.Error("an unset widget should fall back to the default")
	}

	custom := Dashboard([]string{"quota_weekly", "quota_5h"}, map[string]string{"quota_5h": "5h"})
	got := NewBase(core.ProviderSpec{ID: "test", Dashboard: custom}).DashboardWidget()
	if len(got.GaugePriority) != 2 || got.GaugePriority[0] != "quota_weekly" {
		t.Errorf("GaugePriority = %v", got.GaugePriority)
	}
	if got.MetricLabelOverrides["quota_5h"] != "5h" {
		t.Errorf("MetricLabelOverrides = %v", got.MetricLabelOverrides)
	}
}

func TestTruncate(t *testing.T) {
	tests := []struct {
		name   string
		input  string
		maxLen int
		want   string
	}{
		{name: "empty string with maxLen 0", input: "", maxLen: 0, want: ""},
		{name: "empty string with maxLen 5", input: "", maxLen: 5, want: ""},
		{name: "string shorter than maxLen", input: "hello", maxLen: 10, want: "hello"},
		{name: "string equal to maxLen", input: "hello", maxLen: 5, want: "hello"},
		{name: "string longer than maxLen", input: "hello world", maxLen: 8, want: "hello w…"},
		{name: "maxLen is 1", input: "hello", maxLen: 1, want: "…"},
		{name: "maxLen is 0", input: "hello", maxLen: 0, want: "…"},
		{name: "maxLen is negative", input: "hello", maxLen: -2, want: "…"},
		{name: "unicode multi-byte runes within limit", input: "👋🌍✨🚀", maxLen: 4, want: "👋🌍✨🚀"},
		{name: "unicode multi-byte runes truncated", input: "👋🌍✨🚀🎉", maxLen: 4, want: "👋🌍✨…"},
		{name: "mixed ASCII and CJK", input: "Hello世界你好", maxLen: 8, want: "Hello世界…"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Truncate(tt.input, tt.maxLen); got != tt.want {
				t.Errorf("Truncate(%q, %d) = %q, want %q", tt.input, tt.maxLen, got, tt.want)
			}
		})
	}
}

func float64Ptr(v float64) *float64 { return &v }

func TestParseFloat(t *testing.T) {
	tests := []struct {
		input string
		want  *float64
	}{
		{"100", float64Ptr(100)},
		{"3.14", float64Ptr(3.14)},
		{"", nil},
		{"abc", nil},
		{" 42 ", float64Ptr(42)},
	}

	for _, tt := range tests {
		got := parseFloat(tt.input)
		if tt.want == nil {
			if got != nil {
				t.Errorf("parseFloat(%q) = %v, want nil", tt.input, *got)
			}
		} else {
			if got == nil {
				t.Errorf("parseFloat(%q) = nil, want %v", tt.input, *tt.want)
			} else if *got != *tt.want {
				t.Errorf("parseFloat(%q) = %v, want %v", tt.input, *got, *tt.want)
			}
		}
	}
}

func TestParseResetTime(t *testing.T) {
	ts := parseResetTime("1700000000")
	if ts == nil {
		t.Fatal("expected non-nil for unix timestamp")
	}
	expected := time.Unix(1700000000, 0)
	if !ts.Equal(expected) {
		t.Errorf("got %v, want %v", ts, expected)
	}

	ts = parseResetTime("2025-01-01T00:00:00Z")
	if ts == nil {
		t.Fatal("expected non-nil for RFC3339")
	}

	before := time.Now()
	ts = parseResetTime("30s")
	if ts == nil {
		t.Fatal("expected non-nil for duration")
	}
	if ts.Before(before.Add(29 * time.Second)) {
		t.Error("duration parse too far in past")
	}

	ts = parseResetTime("")
	if ts != nil {
		t.Error("expected nil for empty")
	}
}

func TestRedactHeaders(t *testing.T) {
	h := http.Header{}
	h.Set("Authorization", "Bearer sk-1234567890abcdef")
	h.Set("Content-Type", "application/json")
	h.Set("X-RateLimit-Remaining", "42")

	redacted := RedactHeaders(h)

	if redacted["Authorization"] == "Bearer sk-1234567890abcdef" {
		t.Error("Authorization should be redacted")
	}
	if redacted["Content-Type"] != "application/json" {
		t.Error("Content-Type should not be redacted")
	}
	if redacted["X-Ratelimit-Remaining"] != "42" {
		t.Errorf("X-RateLimit-Remaining = %q, want '42'", redacted["X-Ratelimit-Remaining"])
	}
}

func TestApplyRateLimitGroup(t *testing.T) {
	t.Run("uninitialized snapshot with limit, remaining, and reset headers", func(t *testing.T) {
		snap := &core.UsageSnapshot{}
		h := http.Header{}
		h.Set("X-RateLimit-Limit", "1000")
		h.Set("X-RateLimit-Remaining", "500")
		h.Set("X-RateLimit-Reset", "1700000000")

		ApplyRateLimitGroup(h, snap, "requests", "req", "1m", "X-RateLimit-Limit", "X-RateLimit-Remaining", "X-RateLimit-Reset")

		if snap.Metrics == nil {
			t.Fatal("expected snap.Metrics to be initialized")
		}
		if snap.Resets == nil {
			t.Fatal("expected snap.Resets to be initialized")
		}
		metric, ok := snap.Metrics["requests"]
		if !ok {
			t.Fatal("expected snap.Metrics['requests'] to exist")
		}
		if metric.Limit == nil || *metric.Limit != 1000 {
			t.Errorf("got limit %v, want 1000", metric.Limit)
		}
		if metric.Remaining == nil || *metric.Remaining != 500 {
			t.Errorf("got remaining %v, want 500", metric.Remaining)
		}
		if metric.Unit != "req" || metric.Window != "1m" {
			t.Errorf("got unit %q window %q, want 'req' and '1m'", metric.Unit, metric.Window)
		}
		reset, ok := snap.Resets["requests_reset"]
		if !ok {
			t.Fatal("expected snap.Resets['requests_reset'] to exist")
		}
		expectedReset := time.Unix(1700000000, 0)
		if !reset.Equal(expectedReset) {
			t.Errorf("got reset %v, want %v", reset, expectedReset)
		}
	})

	t.Run("nil snapshot does not panic", func(t *testing.T) {
		h := http.Header{}
		h.Set("X-RateLimit-Limit", "1000")
		h.Set("X-RateLimit-Remaining", "500")
		h.Set("X-RateLimit-Reset", "1700000000")

		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("unexpected panic on nil snapshot: %v", r)
			}
		}()

		ApplyRateLimitGroup(h, nil, "requests", "req", "1m", "X-RateLimit-Limit", "X-RateLimit-Remaining", "X-RateLimit-Reset")
	})

	t.Run("header without rate limits returns gracefully without modifying empty snapshot", func(t *testing.T) {
		snap := &core.UsageSnapshot{}
		h := http.Header{}

		ApplyRateLimitGroup(h, snap, "requests", "req", "1m", "X-RateLimit-Limit", "X-RateLimit-Remaining", "X-RateLimit-Reset")

		if snap.Metrics != nil {
			t.Errorf("expected snap.Metrics to remain nil, got %v", snap.Metrics)
		}
		if snap.Resets != nil {
			t.Errorf("expected snap.Resets to remain nil, got %v", snap.Resets)
		}
	})
}

func TestAnyPathModifiedAfter_SeesNestedFileChanges(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "projects", "-home-user")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	session := filepath.Join(project, "session.jsonl")
	if err := os.WriteFile(session, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	for _, p := range []string{session, project, filepath.Join(root, "projects")} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	since := time.Now().Add(-time.Minute)

	if AnyPathModifiedAfter([]string{filepath.Join(root, "projects")}, since) {
		t.Fatal("nothing modified since cutoff, want false")
	}

	// Appending to a nested session log leaves every directory mtime alone.
	if err := os.WriteFile(session, []byte("{}\n{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(root, "projects"), old, old); err != nil {
		t.Fatal(err)
	}
	if !AnyPathModifiedAfter([]string{filepath.Join(root, "projects")}, since) {
		t.Fatal("nested session file was appended, want true")
	}
}
