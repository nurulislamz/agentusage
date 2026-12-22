package gemini_cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

func TestFetch_ReadsLocalData(t *testing.T) {
	tmpDir := t.TempDir()

	creds := oauthCreds{
		Scope:      "openid https://www.googleapis.com/auth/cloud-platform",
		ExpiryDate: 4102444800000, // 2100-01-01 in millis
	}
	writeJSON(t, filepath.Join(tmpDir, "oauth_creds.json"), creds)

	accounts := googleAccounts{
		Active: "test@example.com",
	}
	writeJSON(t, filepath.Join(tmpDir, "google_accounts.json"), accounts)

	settings := map[string]interface{}{
		"security": map[string]interface{}{
			"auth": map[string]interface{}{
				"selectedType": "oauth-personal",
			},
		},
	}
	writeJSON(t, filepath.Join(tmpDir, "settings.json"), settings)

	os.WriteFile(filepath.Join(tmpDir, "installation_id"), []byte("test-uuid-1234"), 0644)

	p := New()
	acct := testGeminiCLIAccount("test-gemini-cli", tmpDir)

	snap, err := p.Fetch(context.Background(), acct)
	if err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}

	if snap.Status != core.StatusOK {
		t.Errorf("Status = %v, want OK; message = %s", snap.Status, snap.Message)
	}

	if snap.Raw["account_email"] != "test@example.com" {
		t.Errorf("account_email = %q, want test@example.com", snap.Raw["account_email"])
	}

	if snap.Raw["oauth_status"] != "valid" {
		t.Errorf("oauth_status = %q, want valid", snap.Raw["oauth_status"])
	}

	if snap.Raw["auth_type"] != "oauth-personal" {
		t.Errorf("auth_type = %q, want oauth-personal", snap.Raw["auth_type"])
	}

	if snap.Raw["installation_id"] != "test-uuid-1234" {
		t.Errorf("installation_id = %q, want test-uuid-1234", snap.Raw["installation_id"])
	}
}

func TestFetch_ExpiredOAuth(t *testing.T) {
	tmpDir := t.TempDir()

	creds := oauthCreds{
		ExpiryDate: 1000000000000, // 2001 — long expired
	}
	writeJSON(t, filepath.Join(tmpDir, "oauth_creds.json"), creds)

	p := New()
	acct := testGeminiCLIAccount("test-expired", tmpDir)

	snap, err := p.Fetch(context.Background(), acct)
	if err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}

	if snap.Status != core.StatusAuth {
		t.Errorf("Status = %v, want auth; message = %s", snap.Status, snap.Message)
	}

	if snap.Raw["oauth_status"] != "expired" {
		t.Errorf("oauth_status = %q, want expired", snap.Raw["oauth_status"])
	}
}

func TestFetch_NoData(t *testing.T) {
	tmpDir := t.TempDir()

	p := New()
	acct := testGeminiCLIAccount("test-empty", tmpDir)

	snap, err := p.Fetch(context.Background(), acct)
	if err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}

	if snap.Status != core.StatusError {
		t.Errorf("Status = %v, want error", snap.Status)
	}
}

func TestFetch_UsageAPI(t *testing.T) {
	var tokenCalled, loadCalled, quotaCalled bool

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			tokenCalled = true
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"access_token":"ya29.fresh","expires_in":3600,"token_type":"Bearer"}`)
		case "/v1internal:loadCodeAssist":
			loadCalled = true
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"cloudaicompanionProject":"test-project-123","currentTier":{"id":"free-tier","name":"Free Tier"}}`)
		case "/v1internal:retrieveUserQuota":
			quotaCalled = true
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"buckets":[
				{"modelId":"gemini-2.5-flash","remainingFraction":0.75,"resetTime":"2099-01-01T00:00:00Z","tokenType":"requests"},
				{"modelId":"gemini-2.5-pro","remainingFraction":0.10,"resetTime":"2099-01-01T00:00:00Z","tokenType":"requests"}
			]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	tmpDir := t.TempDir()

	creds := oauthCreds{
		ExpiryDate:   1000000000000, // 2001 — expired
		RefreshToken: "1//refresh-token-test",
	}
	writeJSON(t, filepath.Join(tmpDir, "oauth_creds.json"), creds)

	accounts := googleAccounts{Active: "test@example.com"}
	writeJSON(t, filepath.Join(tmpDir, "google_accounts.json"), accounts)

	ctx := context.Background()
	stubOAuthClient(t)

	accessToken, err := refreshAccessTokenWithEndpoint(ctx, creds.RefreshToken, server.URL+"/token", nil)
	if err != nil {
		t.Fatalf("refreshAccessToken() error: %v", err)
	}
	if accessToken != "ya29.fresh" {
		t.Errorf("accessToken = %q, want ya29.fresh", accessToken)
	}
	if !tokenCalled {
		t.Error("token endpoint was not called")
	}

	resp, err := loadCodeAssistDetailsWithEndpoint(ctx, accessToken, "", server.URL, nil)
	if err != nil {
		t.Fatalf("loadCodeAssist() error: %v", err)
	}
	projectID := resp.CloudAICompanionProject
	if projectID != "test-project-123" {
		t.Errorf("projectID = %q, want test-project-123", projectID)
	}
	if !loadCalled {
		t.Error("loadCodeAssist endpoint was not called")
	}

	quota, method, err := retrieveUserQuotaWithEndpoint(ctx, accessToken, projectID, server.URL, nil)
	if err != nil {
		t.Fatalf("retrieveUserQuota() error: %v", err)
	}
	if method != "retrieveUserQuota" {
		t.Fatalf("method = %q, want retrieveUserQuota", method)
	}
	if len(quota.Buckets) != 2 {
		t.Fatalf("got %d buckets, want 2", len(quota.Buckets))
	}
	if !quotaCalled {
		t.Error("retrieveUserQuota endpoint was not called")
	}

	flash := quota.Buckets[0]
	if flash.ModelID != "gemini-2.5-flash" {
		t.Errorf("bucket[0].ModelID = %q, want gemini-2.5-flash", flash.ModelID)
	}
	if flash.RemainingFraction == nil || *flash.RemainingFraction != 0.75 {
		t.Errorf("bucket[0].RemainingFraction = %v, want 0.75", flash.RemainingFraction)
	}

	pro := quota.Buckets[1]
	if pro.ModelID != "gemini-2.5-pro" {
		t.Errorf("bucket[1].ModelID = %q, want gemini-2.5-pro", pro.ModelID)
	}
	if pro.RemainingFraction == nil || *pro.RemainingFraction != 0.10 {
		t.Errorf("bucket[1].RemainingFraction = %v, want 0.10", pro.RemainingFraction)
	}
}

func TestFetch_UsageAPI_DoesNotFallbackToLegacyMethod(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1internal:retrieveUserQuota":
			http.NotFound(w, r)
		case "/v1internal:retrieveUserUsage":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"buckets":[{"modelId":"gemini-3-pro-preview","remainingFraction":0.02,"resetTime":"2099-01-01T00:00:00Z","tokenType":"REQUESTS"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	if _, _, err := retrieveUserQuotaWithEndpoint(context.Background(), "test-token", "test-project", server.URL, nil); err == nil {
		t.Fatalf("retrieveUserQuotaWithEndpoint() error = nil, want not found error")
	}
}

func TestFetch_QuotaLimitMessageFallback(t *testing.T) {
	tmpDir := t.TempDir()

	writeJSON(t, filepath.Join(tmpDir, "oauth_creds.json"), oauthCreds{
		ExpiryDate: 4102444800000,
		// No refresh token to force local-only mode.
	})
	writeJSON(t, filepath.Join(tmpDir, "google_accounts.json"), googleAccounts{Active: "test@example.com"})

	chatDir := filepath.Join(tmpDir, "tmp", "proj-hash", "chats")
	if err := os.MkdirAll(chatDir, 0o755); err != nil {
		t.Fatalf("mkdir chat dir: %v", err)
	}
	writeJSON(t, filepath.Join(chatDir, "session-2026-02-01T10-00-quota.json"), map[string]any{
		"sessionId":   "session-1",
		"startTime":   "2026-02-01T10:00:00Z",
		"lastUpdated": "2026-02-01T10:05:00Z",
		"messages": []map[string]any{
			{"type": "gemini", "timestamp": "2026-02-01T10:01:00Z", "content": "Usage limit reached for all Pro models.\n/stats for usage details"},
		},
	})

	p := New()
	snap, err := p.Fetch(context.Background(), testGeminiCLIAccount("test-gemini-cli", tmpDir))
	if err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}
	if snap.Status != core.StatusLimited {
		t.Fatalf("status = %v, want limited", snap.Status)
	}
	q, ok := snap.Metrics["quota"]
	if !ok || q.Used == nil || *q.Used != 100 {
		t.Fatalf("quota metric = %+v, want used=100", q)
	}
}

func TestApplyQuotaBuckets(t *testing.T) {
	snap := core.UsageSnapshot{
		Metrics: make(map[string]core.Metric),
		Resets:  make(map[string]time.Time),
		Raw:     make(map[string]string),
	}

	result := applyQuotaBuckets(&snap, []bucketInfo{
		{ModelID: "gemini-3-pro-preview", TokenType: "REQUESTS", RemainingFraction: float64Ptr(0.02), ResetTime: "2099-01-01T00:00:00Z"},
		{ModelID: "gemini-3-pro-preview_vertex", TokenType: "REQUESTS", RemainingFraction: float64Ptr(0.04), ResetTime: "2099-01-01T00:00:00Z"},
		{ModelID: "gemini-3-flash-preview", TokenType: "REQUESTS", RemainingFraction: float64Ptr(0.95), ResetTime: "2099-01-01T00:00:00Z"},
	})

	if result.modelCount != 2 {
		t.Fatalf("modelCount = %d, want 2", result.modelCount)
	}
	if result.worstFraction != 0.02 {
		t.Fatalf("worstFraction = %.2f, want 0.02", result.worstFraction)
	}

	quota, ok := snap.Metrics["quota"]
	if !ok || quota.Used == nil {
		t.Fatalf("missing quota metric: %+v", quota)
	}
	if *quota.Used != 98 {
		t.Fatalf("quota used = %.1f, want 98", *quota.Used)
	}

	if _, ok := snap.Metrics["quota_pro"]; !ok {
		t.Fatal("missing quota_pro metric")
	}
	if _, ok := snap.Metrics["quota_flash"]; !ok {
		t.Fatal("missing quota_flash metric")
	}
	if _, ok := snap.Metrics["quota_model_gemini_3_pro_preview_requests"]; !ok {
		t.Fatal("missing per-model quota metric")
	}
}

func TestApplyQuotaBuckets_IgnoresExpiredBuckets(t *testing.T) {
	now := time.Now().UTC()
	snap := core.UsageSnapshot{
		Metrics: make(map[string]core.Metric),
		Resets:  make(map[string]time.Time),
		Raw:     make(map[string]string),
	}

	result := applyQuotaBuckets(&snap, []bucketInfo{
		{ModelID: "gemini-3-pro-preview", TokenType: "REQUESTS", RemainingFraction: float64Ptr(0), ResetTime: now.Add(-1 * time.Hour).Format(time.RFC3339)},
		{ModelID: "gemini-3-flash-preview", TokenType: "REQUESTS", RemainingFraction: float64Ptr(0.98), ResetTime: now.Add(2 * time.Hour).Format(time.RFC3339)},
	})

	if result.modelCount != 1 {
		t.Fatalf("modelCount = %d, want 1 active model", result.modelCount)
	}
	if result.worstFraction != 0.98 {
		t.Fatalf("worstFraction = %.2f, want 0.98", result.worstFraction)
	}

	quota, ok := snap.Metrics["quota"]
	if !ok || quota.Used == nil {
		t.Fatalf("missing quota metric: %+v", quota)
	}
	if *quota.Used != 2 {
		t.Fatalf("quota used = %.1f, want 2", *quota.Used)
	}

	if _, ok := snap.Metrics["quota_model_gemini_3_pro_preview_requests"]; ok {
		t.Fatal("expired bucket should not produce a quota metric")
	}
	if got := snap.Raw["quota_expired_buckets_ignored"]; got != "1" {
		t.Fatalf("quota_expired_buckets_ignored = %q, want 1", got)
	}
}

func TestFormatWindow(t *testing.T) {
	tests := []struct {
		name string
		dur  string
		want string
	}{
		{"30 minutes", "30m", "30m"},
		{"2 hours", "2h0m0s", "2h"},
		{"2h30m", "2h30m", "2h30m"},
		{"25 hours", "25h0m0s", "~1 day"},
		{"72 hours", "72h0m0s", "~3d"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dur, err := time.ParseDuration(tt.dur)
			if err != nil {
				t.Fatalf("parseDuration(%q): %v", tt.dur, err)
			}
			got := formatWindow(dur)
			if got != tt.want {
				t.Errorf("formatWindow(%s) = %q, want %q", tt.dur, got, tt.want)
			}
		})
	}
}

func writeJSON(t *testing.T, path string, v interface{}) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %s: %v", path, err)
	}
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func float64Ptr(v float64) *float64 {
	return &v
}

func testGeminiCLIAccount(id, configDir string) core.AccountConfig {
	acct := core.AccountConfig{
		ID:       id,
		Provider: "gemini_cli",
		// A missing binary keeps Fetch from running the machine's real
		// `gemini --version`.
		Binary:       filepath.Join(configDir, "no-gemini-binary"),
		RuntimeHints: map[string]string{"config_dir": configDir},
	}
	acct.SetHint("config_dir", configDir)
	return acct
}

// stubOAuthClient makes token refreshes use a fake client for the test.
func stubOAuthClient(t *testing.T) {
	t.Helper()
	orig := loadOAuthClient
	loadOAuthClient = func() (oauthClient, error) {
		return oauthClient{id: "123-test.apps.googleusercontent.com", secret: "GOCSPX-test"}, nil
	}
	t.Cleanup(func() { loadOAuthClient = orig })
}

func TestFindOAuthClientIn(t *testing.T) {
	const (
		id     = "123456789-abcdef.apps.googleusercontent.com"
		secret = "GOCSPX-fake_Secret-value"
	)
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("bundle", func(t *testing.T) {
		pkg := t.TempDir()
		write(filepath.Join(pkg, "bundle", "chunk-A.js"), `var OTHER_SECRET = "GOCSPX-unrelated";`)
		write(filepath.Join(pkg, "bundle", "chunk-B.js"),
			`var OAUTH_CLIENT_ID = "`+id+`";`+"\n"+`var OAUTH_CLIENT_SECRET = "`+secret+`";`)
		got, ok := findOAuthClientIn(pkg)
		if !ok || got.id != id || got.secret != secret {
			t.Fatalf("got %+v ok=%v", got, ok)
		}
	})

	t.Run("legacy core package", func(t *testing.T) {
		pkg := t.TempDir()
		write(filepath.Join(pkg, "node_modules", "@google", "gemini-cli-core", "dist", "src", "code_assist", "oauth2.js"),
			`const OAUTH_CLIENT_ID = '`+id+`';`+"\n"+`const OAUTH_CLIENT_SECRET = '`+secret+`';`)
		got, ok := findOAuthClientIn(pkg)
		if !ok || got.id != id || got.secret != secret {
			t.Fatalf("got %+v ok=%v", got, ok)
		}
	})

	t.Run("missing", func(t *testing.T) {
		if _, ok := findOAuthClientIn(t.TempDir()); ok {
			t.Fatal("expected not found")
		}
	})
}
