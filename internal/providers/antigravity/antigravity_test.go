package antigravity

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

func TestProvider_MetadataAndWidgets(t *testing.T) {
	p := New()
	if p.ID() != "antigravity" {
		t.Errorf("ID() = %q, want antigravity", p.ID())
	}
	spec := p.Spec()
	if spec.Info.Name != "Antigravity CLI" {
		t.Errorf("Name = %q, want 'Antigravity CLI'", spec.Info.Name)
	}
	if spec.Auth.DefaultAccountID != "antigravity" {
		t.Errorf("DefaultAccountID = %q, want antigravity", spec.Auth.DefaultAccountID)
	}
	if len(spec.Setup.Quickstart) == 0 {
		t.Error("expected non-empty quickstart")
	}

	if len(New().DashboardWidget().GaugePriority) == 0 {
		t.Error("expected quota gauges")
	}
}

func TestFetchQuotaFromAPI(t *testing.T) {
	quotaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1internal:retrieveUserQuotaSummary" {
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("User-Agent"); got != "antigravity" {
			t.Errorf("User-Agent = %q, want antigravity", got)
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			t.Errorf("missing bearer auth: %q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`{
			"groups": [
				{
					"displayName": "Gemini Models",
					"buckets": [
						{"bucketId":"gemini-weekly","remainingFraction":0.3787134,"resetTime":"2030-09-02T03:31:19Z","window":"weekly"},
						{"bucketId":"gemini-5h","remainingFraction":0,"resetTime":"2030-08-29T16:49:43Z","window":"5h"}
					]
				},
				{
					"displayName": "Claude and GPT models",
					"buckets": [
						{"bucketId":"3p-weekly","remainingFraction":0,"resetTime":"2030-09-02T23:42:57Z","window":"weekly"},
						{"bucketId":"3p-5h","remainingFraction":0.6616888,"resetTime":"2030-08-29T19:39:50Z","window":"5h"}
					]
				}
			]
		}`))
	}))
	defer quotaServer.Close()

	configDir := t.TempDir()
	writeTestToken(t, filepath.Join(configDir, oauthTokenFile), "access-token", "2030-01-01T00:00:00Z", "refresh-token")

	p := New()
	p.HTTPClient = quotaServer.Client()
	snap, err := p.Fetch(context.Background(), core.AccountConfig{
		ID:       "antigravity-chaos",
		Provider: "antigravity",
		ProviderPaths: map[string]string{
			"config_dir": configDir,
		},
		RuntimeHints: map[string]string{
			"box_name":       "chaos",
			"quota_endpoint": quotaServer.URL + "/v1internal",
		},
	})
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if snap.Status != core.StatusLimited {
		t.Fatalf("status = %q, want %q", snap.Status, core.StatusLimited)
	}
	if got := *snap.Metrics["quota_gemini_5h"].Remaining; got != 0 {
		t.Errorf("quota_gemini_5h = %v, want 0", got)
	}
	if got := *snap.Metrics["quota_gemini_weekly"].Remaining; math.Abs(got-37.87134) > 0.001 {
		t.Errorf("quota_gemini_weekly = %v, want ~37.87134", got)
	}
	if got := *snap.Metrics["quota_claude_5h"].Remaining; math.Abs(got-66.16888) > 0.001 {
		t.Errorf("quota_claude_5h = %v, want ~66.16888", got)
	}
	if snap.Raw["quota_source"] != "retrieveUserQuotaSummary" {
		t.Errorf("quota_source = %q", snap.Raw["quota_source"])
	}
	if snap.Attributes["box"] != "chaos" {
		t.Errorf("box = %q, want chaos", snap.Attributes["box"])
	}
	if snap.Raw["oauth_status"] != "valid" {
		t.Errorf("oauth_status = %q, want valid", snap.Raw["oauth_status"])
	}
}

func TestFetch_ContextCancelled(t *testing.T) {
	p := New()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := p.Fetch(ctx, core.AccountConfig{
		ID:       "antigravity",
		Provider: "antigravity",
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Fetch() error = %v, want context.Canceled", err)
	}
}

func TestFetchMissingTokenIsAuth(t *testing.T) {
	p := New()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	snap, err := p.Fetch(ctx, core.AccountConfig{
		ID:       "antigravity",
		Provider: "antigravity",
		Binary:   filepath.Join(t.TempDir(), "no-such-agy"),
		ProviderPaths: map[string]string{
			"config_dir": t.TempDir(),
		},
	})
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if snap.Status != core.StatusAuth {
		t.Fatalf("status = %q, want %q", snap.Status, core.StatusAuth)
	}
	if snap.Diagnostics["auth_error"] == "" {
		t.Error("expected auth_error diagnostic")
	}
}

func TestFetchUsesValidAccessToken(t *testing.T) {
	quotaHits := 0
	quotaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "retrieveUserQuotaSummary") {
			quotaHits++
		}
		if r.Header.Get("Authorization") != "Bearer new-access" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`{
			"groups":[{"buckets":[
				{"bucketId":"gemini-5h","remainingFraction":0.5,"resetTime":"2030-01-01T00:00:00Z"},
				{"bucketId":"gemini-weekly","remainingFraction":0.9,"resetTime":"2030-01-08T00:00:00Z"}
			]}]
		}`))
	}))
	defer quotaServer.Close()

	configDir := t.TempDir()
	writeTestToken(t, filepath.Join(configDir, oauthTokenFile), "new-access", time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano), "refresh-token")

	p := New()
	p.HTTPClient = quotaServer.Client()
	snap, err := p.Fetch(context.Background(), core.AccountConfig{
		ID:       "antigravity-chaos",
		Provider: "antigravity",
		ProviderPaths: map[string]string{
			"config_dir": configDir,
		},
		RuntimeHints: map[string]string{
			"model":          "gemini-2.5-pro",
			"quota_endpoint": quotaServer.URL + "/v1internal",
		},
	})
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if snap.Status != core.StatusOK {
		t.Fatalf("status = %q, want ok; msg=%s diag=%v", snap.Status, snap.Message, snap.Diagnostics)
	}
	if quotaHits != 1 {
		t.Fatalf("quota hits = %d, want 1", quotaHits)
	}
	if got := *snap.Metrics["quota_gemini_5h"].Remaining; got != 50 {
		t.Errorf("quota_gemini_5h = %v, want 50", got)
	}
	if snap.Attributes["model"] != "gemini-2.5-pro" {
		t.Errorf("model = %q, want gemini-2.5-pro", snap.Attributes["model"])
	}
}

func TestFetch_EmptyBucketsIsError(t *testing.T) {
	quotaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"groups": []}`))
	}))
	defer quotaServer.Close()

	configDir := t.TempDir()
	writeTestToken(t, filepath.Join(configDir, oauthTokenFile), "valid-token", "2030-01-01T00:00:00Z", "")

	p := New()
	p.HTTPClient = quotaServer.Client()
	snap, err := p.Fetch(context.Background(), core.AccountConfig{
		ID:       "antigravity",
		Provider: "antigravity",
		ProviderPaths: map[string]string{
			"config_dir": configDir,
		},
		RuntimeHints: map[string]string{
			"quota_endpoint": quotaServer.URL + "/v1internal",
		},
	})
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if snap.Status != core.StatusError {
		t.Fatalf("status = %q, want %q", snap.Status, core.StatusError)
	}
	if !strings.Contains(snap.Message, "no buckets") {
		t.Errorf("Message = %q, want no buckets error", snap.Message)
	}
}

func TestFetch_APINonAuthError(t *testing.T) {
	quotaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}))
	defer quotaServer.Close()

	configDir := t.TempDir()
	writeTestToken(t, filepath.Join(configDir, oauthTokenFile), "valid-token", "2030-01-01T00:00:00Z", "")

	p := New()
	p.HTTPClient = quotaServer.Client()
	snap, err := p.Fetch(context.Background(), core.AccountConfig{
		ID:       "antigravity",
		Provider: "antigravity",
		ProviderPaths: map[string]string{
			"config_dir": configDir,
		},
		RuntimeHints: map[string]string{
			"quota_endpoint": quotaServer.URL + "/v1internal",
		},
	})
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if snap.Status != core.StatusError {
		t.Fatalf("status = %q, want %q", snap.Status, core.StatusError)
	}
	if !strings.Contains(snap.Message, "request failed") {
		t.Errorf("Message = %q, want request failed", snap.Message)
	}
}

func TestFetch_APIAuth401Error_RetrySucceeds(t *testing.T) {
	attempt := 0
	quotaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempt++
		if attempt == 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Authorization") != "Bearer refreshed-token" {
			t.Errorf("expected bearer refreshed-token, got %s", r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`{
			"groups":[{"buckets":[
				{"bucketId":"gemini-5h","remainingFraction":0.8,"resetTime":"2030-01-01T00:00:00Z"}
			]}]
		}`))
	}))
	defer quotaServer.Close()

	t.Setenv(oauthClientIDEnv, "cid")
	t.Setenv(oauthClientSecretEnv, "csec")

	configDir := t.TempDir()
	tokenPath := filepath.Join(configDir, oauthTokenFile)
	writeTestToken(t, tokenPath, "initial-token", "2030-01-01T00:00:00Z", "my-refresh-token")

	p := New()
	p.HTTPClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Path, "token") {
				rec := httptest.NewRecorder()
				_, _ = rec.WriteString(`{"access_token": "refreshed-token", "expires_in": 3600}`)
				return rec.Result(), nil
			}
			return quotaServer.Client().Transport.RoundTrip(req)
		}),
	}
	snap, err := p.Fetch(context.Background(), core.AccountConfig{
		ID:       "antigravity",
		Provider: "antigravity",
		ProviderPaths: map[string]string{
			"config_dir": configDir,
		},
		RuntimeHints: map[string]string{
			"quota_endpoint": quotaServer.URL + "/v1internal",
		},
	})
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if snap.Status != core.StatusOK {
		t.Fatalf("status = %q, want ok; msg=%s", snap.Status, snap.Message)
	}
	if snap.Raw["oauth_status"] != "refreshed_after_401" {
		t.Errorf("oauth_status = %q, want refreshed_after_401", snap.Raw["oauth_status"])
	}
}

func TestFetch_APIAuth401Error_RetryFails(t *testing.T) {
	quotaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer quotaServer.Close()

	t.Setenv(oauthClientIDEnv, "cid")
	t.Setenv(oauthClientSecretEnv, "csec")

	configDir := t.TempDir()
	tokenPath := filepath.Join(configDir, oauthTokenFile)
	writeTestToken(t, tokenPath, "rejected-token", "2030-01-01T00:00:00Z", "my-refresh-token")

	p := New()
	p.HTTPClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Path, "token") {
				rec := httptest.NewRecorder()
				_, _ = rec.WriteString(`{"access_token": "second-rejected-token", "expires_in": 3600}`)
				return rec.Result(), nil
			}
			return quotaServer.Client().Transport.RoundTrip(req)
		}),
	}
	snap, err := p.Fetch(context.Background(), core.AccountConfig{
		ID:       "antigravity",
		Provider: "antigravity",
		ProviderPaths: map[string]string{
			"config_dir": configDir,
		},
		RuntimeHints: map[string]string{
			"quota_endpoint": quotaServer.URL + "/v1internal",
		},
	})
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if snap.Status != core.StatusAuth {
		t.Fatalf("status = %q, want %q", snap.Status, core.StatusAuth)
	}
	if !strings.Contains(snap.Message, "rejected credentials") {
		t.Errorf("Message = %q, want credentials rejected", snap.Message)
	}
}

func TestFetch_APIAuth403Error_NoRefresh(t *testing.T) {
	quotaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "forbidden", http.StatusForbidden)
	}))
	defer quotaServer.Close()

	tokenRefreshed := false
	p := New()
	p.HTTPClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Path, "token") {
				tokenRefreshed = true
			}
			return quotaServer.Client().Transport.RoundTrip(req)
		}),
	}

	configDir := t.TempDir()
	tokenPath := filepath.Join(configDir, oauthTokenFile)
	writeTestToken(t, tokenPath, "valid-token", "2030-01-01T00:00:00Z", "refresh-token")

	snap, err := p.Fetch(context.Background(), core.AccountConfig{
		ID:       "antigravity",
		Provider: "antigravity",
		ProviderPaths: map[string]string{
			"config_dir": configDir,
		},
		RuntimeHints: map[string]string{
			"quota_endpoint": quotaServer.URL + "/v1internal",
		},
	})
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if snap.Status != core.StatusAuth {
		t.Errorf("status = %q, want auth", snap.Status)
	}
	if tokenRefreshed {
		t.Error("403 error must not trigger token refresh")
	}
}

func TestFetch_API429RateLimit_NoRefresh(t *testing.T) {
	quotaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "45")
		http.Error(w, "too many requests", http.StatusTooManyRequests)
	}))
	defer quotaServer.Close()

	tokenRefreshed := false
	p := New()
	p.HTTPClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Path, "token") {
				tokenRefreshed = true
			}
			return quotaServer.Client().Transport.RoundTrip(req)
		}),
	}

	configDir := t.TempDir()
	tokenPath := filepath.Join(configDir, oauthTokenFile)
	writeTestToken(t, tokenPath, "valid-token", "2030-01-01T00:00:00Z", "refresh-token")

	snap, err := p.Fetch(context.Background(), core.AccountConfig{
		ID:       "antigravity",
		Provider: "antigravity",
		ProviderPaths: map[string]string{
			"config_dir": configDir,
		},
		RuntimeHints: map[string]string{
			"quota_endpoint": quotaServer.URL + "/v1internal",
		},
	})
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if snap.Status != core.StatusLimited {
		t.Errorf("status = %q, want limited", snap.Status)
	}
	if snap.Diagnostics["retry_after"] != "45s" {
		t.Errorf("retry_after = %q, want 45s", snap.Diagnostics["retry_after"])
	}
	if tokenRefreshed {
		t.Error("429 error must not trigger token refresh")
	}
}

func TestAPIError_Classification(t *testing.T) {
	err401 := &APIError{StatusCode: 401}
	if !err401.IsUnauthorized() {
		t.Error("401 should be unauthorized")
	}
	if err401.IsForbidden() || err401.IsRateLimited() {
		t.Error("401 should not be forbidden or rate limited")
	}

	err403 := &APIError{StatusCode: 403}
	if !err403.IsForbidden() {
		t.Error("403 should be forbidden")
	}
	if err403.IsUnauthorized() || err403.IsRateLimited() {
		t.Error("403 should not be unauthorized or rate limited")
	}

	err429 := &APIError{StatusCode: 429, RetryAfter: 30 * time.Second}
	if !err429.IsRateLimited() {
		t.Error("429 should be rate limited")
	}
	if err429.IsUnauthorized() || err429.IsForbidden() {
		t.Error("429 should not be unauthorized or forbidden")
	}
}

func TestProjectSnapshot_AttributesAndEdgeCases(t *testing.T) {
	// Nil snapshot should be safe no-op
	projectSnapshot(nil, quotaPayload{})

	var snap core.UsageSnapshot
	snap.Attributes = make(map[string]string)
	snap.Metrics = make(map[string]core.Metric)
	snap.Resets = make(map[string]time.Time)

	payload := quotaPayload{
		Product:  "antigravity-pro",
		PlanTier: "enterprise",
		Email:    "developer@example.com",
		Model: quotaModel{
			ID:          "gemini-2.5-flash",
			DisplayName: "Gemini 2.5 Flash",
		},
		Quota: map[string]quotaBucketState{
			"gemini_5h": {
				RemainingFraction: core.Float64Ptr(0.75),
			},
		},
	}

	projectSnapshot(&snap, payload)

	if snap.Attributes["product"] != "antigravity-pro" {
		t.Errorf("product = %q", snap.Attributes["product"])
	}
	if snap.Attributes["plan_tier"] != "enterprise" {
		t.Errorf("plan_tier = %q", snap.Attributes["plan_tier"])
	}
	if snap.Attributes["account_email"] != "developer@example.com" {
		t.Errorf("account_email = %q", snap.Attributes["account_email"])
	}
	if snap.Attributes["model"] != "Gemini 2.5 Flash" {
		t.Errorf("model = %q", snap.Attributes["model"])
	}
	if snap.Attributes["model_id"] != "gemini-2.5-flash" {
		t.Errorf("model_id = %q", snap.Attributes["model_id"])
	}
	if snap.Message != "Antigravity quota" {
		t.Errorf("Message = %q, want 'Antigravity quota'", snap.Message)
	}

	// Test model fallback to ID when DisplayName is empty
	var snap2 core.UsageSnapshot
	snap2.Attributes = make(map[string]string)
	snap2.Metrics = make(map[string]core.Metric)
	snap2.Resets = make(map[string]time.Time)

	payload2 := quotaPayload{
		Model: quotaModel{
			ID: "claude-3-7-sonnet",
		},
		Quota: map[string]quotaBucketState{
			"claude_5h": {
				RemainingFraction: core.Float64Ptr(0.9),
			},
		},
	}
	projectSnapshot(&snap2, payload2)
	if snap2.Attributes["model"] != "claude-3-7-sonnet" {
		t.Errorf("model = %q, want claude-3-7-sonnet", snap2.Attributes["model"])
	}
}

func TestProjectQuotaMetrics_AdvancesPastReset(t *testing.T) {
	past := time.Now().UTC().Add(-10 * time.Minute)
	payload := quotaPayload{
		ReceivedAt: past.Add(-5 * time.Minute),
		Quota: map[string]quotaBucketState{
			"gemini-weekly": {
				RemainingFraction: core.Float64Ptr(0),
				ResetTime:         past.Format(time.RFC3339Nano),
			},
			"gemini-5h": {
				RemainingFraction: core.Float64Ptr(0),
				ResetTime:         past.Format(time.RFC3339Nano),
			},
		},
	}
	var snap core.UsageSnapshot
	snap.Metrics = make(map[string]core.Metric)
	snap.Resets = make(map[string]time.Time)

	projectQuotaMetrics(&snap, payload)

	if rem := metricRemaining(t, snap, "quota_gemini_weekly"); rem != 100 {
		t.Fatalf("quota_gemini_weekly remaining = %v, want 100 after reset passed", rem)
	}
	if rem := metricRemaining(t, snap, "quota_gemini_5h"); rem != 100 {
		t.Fatalf("quota_gemini_5h remaining = %v, want 100 after reset passed", rem)
	}
	reset, ok := snap.Resets["quota_gemini_weekly"]
	if !ok {
		t.Fatal("missing quota_gemini_weekly reset")
	}
	if !reset.After(time.Now().UTC()) {
		t.Fatalf("reset time = %v, expected future timestamp after advancing weekly period", reset)
	}
}

func TestProjectQuotaMetrics_SynthesisAndAliasing(t *testing.T) {
	// Synthesize 5h from weekly when 5h is missing
	payload := quotaPayload{
		Quota: map[string]quotaBucketState{
			"gemini_weekly": {
				RemainingFraction: core.Float64Ptr(0.85),
				ResetTime:         "2030-01-01T00:00:00Z",
			},
			"claude_weekly": {
				RemainingFraction: core.Float64Ptr(0.0),
				ResetTime:         "2030-01-01T00:00:00Z",
			},
			"disabled_pool": {
				RemainingFraction: core.Float64Ptr(0.1),
				Disabled:          true,
			},
			"nil_pool": {
				RemainingFraction: nil,
			},
		},
	}
	var snap core.UsageSnapshot
	snap.Metrics = make(map[string]core.Metric)
	snap.Resets = make(map[string]time.Time)

	projectQuotaMetrics(&snap, payload)

	if got := *snap.Metrics["quota_gemini_5h"].Remaining; got != 100 {
		t.Errorf("quota_gemini_5h synthesized = %v, want 100", got)
	}
	if got := *snap.Metrics["quota_claude_5h"].Remaining; got != 0 {
		t.Errorf("quota_claude_5h synthesized = %v, want 0 when weekly <= 0", got)
	}
	if got := *snap.Metrics["quota_3p_5h"].Remaining; got != 0 {
		t.Errorf("quota_3p_5h synthesized = %v, want 0", got)
	}

	// 3p_5h and 3p_weekly aliasing to claude_5h and claude_weekly
	var snap2 core.UsageSnapshot
	snap2.Metrics = make(map[string]core.Metric)
	snap2.Resets = make(map[string]time.Time)

	payload2 := quotaPayload{
		Quota: map[string]quotaBucketState{
			"3p_5h": {
				RemainingFraction: core.Float64Ptr(0.44),
				ResetTime:         "2030-01-01T00:00:00Z",
			},
			"3p_weekly": {
				RemainingFraction: core.Float64Ptr(0.99),
				ResetTime:         "2030-01-08T00:00:00Z",
			},
		},
	}
	projectQuotaMetrics(&snap2, payload2)
	if got := *snap2.Metrics["quota_claude_5h"].Remaining; got != 44 {
		t.Errorf("quota_claude_5h alias = %v, want 44", got)
	}
	if got := *snap2.Metrics["quota_claude_weekly"].Remaining; got != 99 {
		t.Errorf("quota_claude_weekly alias = %v, want 99", got)
	}
}

func TestProjectQuotaMetrics_ActivePoolSelection(t *testing.T) {
	// Active pool Claude selects Claude worst over Gemini
	payload := quotaPayload{
		Model: quotaModel{DisplayName: "Claude 3.7 Sonnet"},
		Quota: map[string]quotaBucketState{
			"gemini_5h": {RemainingFraction: core.Float64Ptr(0.1)},
			"claude_5h": {RemainingFraction: core.Float64Ptr(0.8)},
		},
	}
	var snap core.UsageSnapshot
	snap.Metrics = make(map[string]core.Metric)
	snap.Resets = make(map[string]time.Time)

	projectQuotaMetrics(&snap, payload)
	if got := *snap.Metrics["quota"].Remaining; got != 80 {
		t.Errorf("overall quota for claude model = %v, want 80", got)
	}

	// Active pool Gemini selects Gemini worst over Claude
	payload.Model.DisplayName = "Gemini 2.5 Pro"
	snap = core.UsageSnapshot{
		Metrics: make(map[string]core.Metric),
		Resets:  make(map[string]time.Time),
	}
	projectQuotaMetrics(&snap, payload)
	if got := *snap.Metrics["quota"].Remaining; got != 10 {
		t.Errorf("overall quota for gemini model = %v, want 10", got)
	}

	// No active pool takes max of both pools
	payload.Model.DisplayName = "custom-orchestrator"
	snap = core.UsageSnapshot{
		Metrics: make(map[string]core.Metric),
		Resets:  make(map[string]time.Time),
	}
	projectQuotaMetrics(&snap, payload)
	if got := *snap.Metrics["quota"].Remaining; got != 80 {
		t.Errorf("overall quota for untargeted model = %v, want 80 (max of 10 and 80)", got)
	}

	// Empty quota yields no overall quota metric
	snapEmpty := core.UsageSnapshot{
		Metrics: make(map[string]core.Metric),
		Resets:  make(map[string]time.Time),
	}
	projectQuotaMetrics(&snapEmpty, quotaPayload{})
	if _, ok := snapEmpty.Metrics["quota"]; ok {
		t.Error("expected no overall quota metric for empty payload")
	}
}

func TestStatusFromQuota_ComprehensiveMatrix(t *testing.T) {
	tests := []struct {
		name       string
		model      string
		snapAttr   string
		quotas     map[string]quotaBucketState
		wantStatus core.Status
	}{
		{
			name:  "gemini model - exhausted (0%)",
			model: "gemini-2.5-pro",
			quotas: map[string]quotaBucketState{
				"gemini_5h": {RemainingFraction: core.Float64Ptr(0.0)},
			},
			wantStatus: core.StatusLimited,
		},
		{
			name:  "gemini model - near limit (10%)",
			model: "gemini-2.5-pro",
			quotas: map[string]quotaBucketState{
				"gemini_5h": {RemainingFraction: core.Float64Ptr(0.10)},
			},
			wantStatus: core.StatusNearLimit,
		},
		{
			name:  "gemini model - ok (50%)",
			model: "gemini-2.5-pro",
			quotas: map[string]quotaBucketState{
				"gemini_5h": {RemainingFraction: core.Float64Ptr(0.50)},
			},
			wantStatus: core.StatusOK,
		},
		{
			name:  "claude model - exhausted",
			model: "claude-3-7-sonnet",
			quotas: map[string]quotaBucketState{
				"claude_5h": {RemainingFraction: core.Float64Ptr(0.0)},
			},
			wantStatus: core.StatusLimited,
		},
		{
			name:  "claude model - near limit",
			model: "claude-3-7-sonnet",
			quotas: map[string]quotaBucketState{
				"claude_5h": {RemainingFraction: core.Float64Ptr(0.14)},
			},
			wantStatus: core.StatusNearLimit,
		},
		{
			name:  "claude model - ok",
			model: "claude-3-7-sonnet",
			quotas: map[string]quotaBucketState{
				"claude_5h": {RemainingFraction: core.Float64Ptr(0.90)},
			},
			wantStatus: core.StatusOK,
		},
		{
			name:  "no model specified - both exhausted -> Limited",
			model: "",
			quotas: map[string]quotaBucketState{
				"gemini_5h": {RemainingFraction: core.Float64Ptr(0.0)},
				"claude_5h": {RemainingFraction: core.Float64Ptr(0.0)},
			},
			wantStatus: core.StatusLimited,
		},
		{
			name:  "no model specified - both near limit -> NearLimit",
			model: "",
			quotas: map[string]quotaBucketState{
				"gemini_5h": {RemainingFraction: core.Float64Ptr(0.10)},
				"claude_5h": {RemainingFraction: core.Float64Ptr(0.12)},
			},
			wantStatus: core.StatusNearLimit,
		},
		{
			name:  "no model specified - one 0 and other near limit -> NearLimit",
			model: "",
			quotas: map[string]quotaBucketState{
				"gemini_5h": {RemainingFraction: core.Float64Ptr(0.0)},
				"claude_5h": {RemainingFraction: core.Float64Ptr(0.10)},
			},
			wantStatus: core.StatusNearLimit,
		},
		{
			name:  "no model specified - reverse one 0 and other near limit -> NearLimit",
			model: "",
			quotas: map[string]quotaBucketState{
				"gemini_5h": {RemainingFraction: core.Float64Ptr(0.10)},
				"claude_5h": {RemainingFraction: core.Float64Ptr(0.0)},
			},
			wantStatus: core.StatusNearLimit,
		},
		{
			name:  "no model specified - one 0 and other healthy -> OK",
			model: "",
			quotas: map[string]quotaBucketState{
				"gemini_5h": {RemainingFraction: core.Float64Ptr(0.0)},
				"claude_5h": {RemainingFraction: core.Float64Ptr(0.80)},
			},
			wantStatus: core.StatusOK,
		},
		{
			name:  "generic pool only - exhausted -> Limited",
			model: "",
			quotas: map[string]quotaBucketState{
				"custom_pool": {RemainingFraction: core.Float64Ptr(0.0)},
			},
			wantStatus: core.StatusLimited,
		},
		{
			name:  "generic pool only - near limit -> NearLimit",
			model: "",
			quotas: map[string]quotaBucketState{
				"custom_pool": {RemainingFraction: core.Float64Ptr(0.08)},
			},
			wantStatus: core.StatusNearLimit,
		},
		{
			name:  "generic pool only - healthy -> OK",
			model: "",
			quotas: map[string]quotaBucketState{
				"custom_pool": {RemainingFraction: core.Float64Ptr(0.75)},
			},
			wantStatus: core.StatusOK,
		},
		{
			name:       "empty quota -> OK",
			model:      "",
			quotas:     map[string]quotaBucketState{},
			wantStatus: core.StatusOK,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			snap := &core.UsageSnapshot{
				Attributes: make(map[string]string),
			}
			if tc.snapAttr != "" {
				snap.Attributes["model"] = tc.snapAttr
			}
			payload := quotaPayload{
				Model: quotaModel{DisplayName: tc.model},
				Quota: tc.quotas,
			}
			got := statusFromQuota(snap, payload)
			if got != tc.wantStatus {
				t.Errorf("statusFromQuota() = %q, want %q", got, tc.wantStatus)
			}
		})
	}
}

func TestWorstQuotaFraction(t *testing.T) {
	// Empty payload
	if _, ok := worstQuotaFraction(quotaPayload{}); ok {
		t.Error("worstQuotaFraction should be false for empty payload")
	}

	// Payload with all nil or disabled
	payload := quotaPayload{
		Quota: map[string]quotaBucketState{
			"q1": {RemainingFraction: nil},
			"q2": {RemainingFraction: core.Float64Ptr(0.2), Disabled: true},
		},
	}
	if _, ok := worstQuotaFraction(payload); ok {
		t.Error("worstQuotaFraction should be false when all disabled/nil")
	}

	// Payload with valid items
	payload.Quota["q3"] = quotaBucketState{RemainingFraction: core.Float64Ptr(0.35)}
	payload.Quota["q4"] = quotaBucketState{RemainingFraction: core.Float64Ptr(0.85)}
	if worst, ok := worstQuotaFraction(payload); !ok || math.Abs(worst-0.35) > 0.001 {
		t.Errorf("worstQuotaFraction = (%v, %v), want (0.35, true)", worst, ok)
	}
}

func TestQuotaResetTime_Parsing(t *testing.T) {
	receivedAt := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)

	// RFC3339Nano
	qNano := quotaBucketState{ResetTime: "2026-08-31T17:00:00.123456789Z"}
	if got := quotaResetTime(qNano, receivedAt); got.IsZero() || got.Nanosecond() != 123456789 {
		t.Errorf("quotaResetTime RFC3339Nano = %v", got)
	}

	// RFC3339
	qRFC := quotaBucketState{ResetTime: "2026-08-31T17:00:00Z"}
	if got := quotaResetTime(qRFC, receivedAt); got.IsZero() || got.Hour() != 17 {
		t.Errorf("quotaResetTime RFC3339 = %v", got)
	}

	// ResetInSeconds fallback
	sec := int64(3600)
	qSec := quotaBucketState{ResetInSeconds: &sec}
	wantSec := receivedAt.Add(time.Hour)
	if got := quotaResetTime(qSec, receivedAt); !got.Equal(wantSec) {
		t.Errorf("quotaResetTime ResetInSeconds = %v, want %v", got, wantSec)
	}

	// Empty ResetTime and nil ResetInSeconds
	qEmpty := quotaBucketState{}
	if got := quotaResetTime(qEmpty, receivedAt); !got.IsZero() {
		t.Errorf("quotaResetTime empty = %v, want zero time", got)
	}

	// Invalid ResetTime format and nil ResetInSeconds
	qInvalid := quotaBucketState{ResetTime: "invalid-time-format"}
	if got := quotaResetTime(qInvalid, receivedAt); !got.IsZero() {
		t.Errorf("quotaResetTime invalid = %v, want zero time", got)
	}
}

func TestPayloadReceivedAt(t *testing.T) {
	customTime := time.Date(2026, 8, 31, 10, 0, 0, 0, time.UTC)
	pCustom := quotaPayload{ReceivedAt: customTime}
	if got := payloadReceivedAt(pCustom); !got.Equal(customTime) {
		t.Errorf("payloadReceivedAt(custom) = %v, want %v", got, customTime)
	}

	pZero := quotaPayload{}
	if got := payloadReceivedAt(pZero); got.IsZero() || time.Since(got) > time.Minute {
		t.Errorf("payloadReceivedAt(zero) = %v, expected recent time", got)
	}
}

func TestQuotaMapFromSummary(t *testing.T) {
	summary := quotaSummaryResponse{
		Groups: []quotaGroup{
			{
				Buckets: []quotaBucket{
					{BucketID: "gemini-5h", RemainingFraction: core.Float64Ptr(0.5), ResetTime: "2030-01-01T00:00:00Z"},
					{BucketID: "   ", RemainingFraction: core.Float64Ptr(0.1)}, // empty BucketID should be skipped
				},
			},
		},
	}
	got := quotaMapFromSummary(summary)
	if len(got) != 1 || got["gemini-5h"].RemainingFraction == nil || *got["gemini-5h"].RemainingFraction != 0.5 {
		t.Fatalf("unexpected map: %+v", got)
	}
}

func TestRetrieveUserQuotaSummary_Branches(t *testing.T) {
	// 1. Nil client creates default client, empty baseURL uses defaultQuotaEndpoint
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, ":retrieveUserQuotaSummary") {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"groups":[]}`))
	}))
	defer ts.Close()

	resp, err := retrieveUserQuotaSummary(context.Background(), "token", ts.URL+"/v1internal", nil)
	if err != nil {
		t.Fatalf("retrieveUserQuotaSummary() error = %v", err)
	}
	if len(resp.Groups) != 0 {
		t.Errorf("groups len = %d, want 0", len(resp.Groups))
	}

	// 2. HTTP Non-200 Error
	tsErr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "permission denied access_token=body-secret", http.StatusForbidden)
	}))
	defer tsErr.Close()

	_, err = retrieveUserQuotaSummary(context.Background(), "token", tsErr.URL+"/v1internal", tsErr.Client())
	if err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Errorf("expected HTTP 403 error, got %v", err)
	}
	if strings.Contains(err.Error(), "body-secret") {
		t.Errorf("quota API error leaked response body: %v", err)
	}

	// 3. Malformed JSON
	tsBadJSON := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{not-json`))
	}))
	defer tsBadJSON.Close()

	_, err = retrieveUserQuotaSummary(context.Background(), "token", tsBadJSON.URL+"/v1internal", tsBadJSON.Client())
	if err == nil || !strings.Contains(err.Error(), "parse retrieveUserQuotaSummary") {
		t.Errorf("expected unmarshal error, got %v", err)
	}

	// 4. Invalid URL / request creation error
	_, err = retrieveUserQuotaSummary(context.Background(), "token", "http://invalid domain with spaces", nil)
	if err == nil {
		t.Error("expected error for invalid URL")
	}
}

func TestFetch_ConcurrencyUnderRace(t *testing.T) {
	quotaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"groups":[{"buckets":[
				{"bucketId":"gemini-5h","remainingFraction":0.6,"resetTime":"2030-01-01T00:00:00Z"},
				{"bucketId":"claude-5h","remainingFraction":0.7,"resetTime":"2030-01-01T00:00:00Z"}
			]}]
		}`))
	}))
	defer quotaServer.Close()

	configDir := t.TempDir()
	writeTestToken(t, filepath.Join(configDir, oauthTokenFile), "access-token", "2030-01-01T00:00:00Z", "")

	p := New()
	p.HTTPClient = quotaServer.Client()

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			snap, err := p.Fetch(context.Background(), core.AccountConfig{
				ID:       fmt.Sprintf("antigravity-%d", idx),
				Provider: "antigravity",
				ProviderPaths: map[string]string{
					"config_dir": configDir,
				},
				RuntimeHints: map[string]string{
					"quota_endpoint": quotaServer.URL + "/v1internal",
				},
			})
			if err != nil {
				t.Errorf("Fetch concurrent error = %v", err)
				return
			}
			if snap.Status != core.StatusOK {
				t.Errorf("snap status = %q, want ok", snap.Status)
			}
		}(i)
	}
	wg.Wait()
}

func writeTestToken(t *testing.T, path, access, expiry, refresh string) {
	t.Helper()
	payload := oauthTokenFilePayload{
		Token: oauthToken{
			AccessToken:  access,
			RefreshToken: refresh,
			TokenType:    "Bearer",
			Expiry:       expiry,
		},
	}
	if err := writeOAuthToken(path, payload); err != nil {
		t.Fatal(err)
	}
}

func metricRemaining(t *testing.T, snap core.UsageSnapshot, key string) float64 {
	t.Helper()
	metric, ok := snap.Metrics[key]
	if !ok || metric.Remaining == nil {
		t.Fatalf("metric %q missing remaining value: %+v", key, metric)
	}
	return *metric.Remaining
}

func frac(v float64) *float64 { return &v }

func TestGeminiBucketsSplitByResetHorizon(t *testing.T) {
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	model := func(f float64, in time.Duration) availableModel {
		m := availableModel{}
		m.QuotaInfo = &struct {
			RemainingFraction *float64 `json:"remainingFraction"`
			ResetTime         string   `json:"resetTime,omitempty"`
		}{frac(f), now.Add(in).Format(time.RFC3339)}
		return m
	}
	got := geminiBuckets(availableModelsResponse{Models: map[string]availableModel{
		"gemini-3-flash":          model(0.7, 5*time.Hour),
		"gemini-3.1-flash-lite":   model(0.4, 4*time.Hour), // tighter 5h model wins
		"gemini-3.8-flash-tiered": model(0.9, 7*24*time.Hour),
		"claude-opus-5-5-high":    model(0.1, 5*time.Hour), // not Gemini
		"tab_flash_lite_preview":  model(0.0, 5*time.Hour), // not Gemini
	}}, now)
	if f := got["gemini-5h"].RemainingFraction; f == nil || *f != 0.4 {
		t.Errorf("gemini-5h = %v, want 0.4", f)
	}
	if f := got["gemini-weekly"].RemainingFraction; f == nil || *f != 0.9 {
		t.Errorf("gemini-weekly = %v, want 0.9", f)
	}
	if len(got) != 2 {
		t.Errorf("buckets = %v, want only gemini-5h and gemini-weekly", got)
	}
}

func TestFetchUsesModelQuotasWhenSummaryForbidden(t *testing.T) {
	reset5h := time.Now().Add(3 * time.Hour).UTC().Format(time.RFC3339)
	resetWk := time.Now().Add(5 * 24 * time.Hour).UTC().Format(time.RFC3339)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "retrieveUserQuotaSummary") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`{"models":{
			"gemini-3-flash":{"quotaInfo":{"remainingFraction":0.25,"resetTime":"` + reset5h + `"}},
			"gemini-3.8-flash-tiered":{"quotaInfo":{"remainingFraction":0.6,"resetTime":"` + resetWk + `"}}
		}}`))
	}))
	defer srv.Close()

	configDir := t.TempDir()
	writeTestToken(t, filepath.Join(configDir, oauthTokenFile), "valid-token", "2030-01-01T00:00:00Z", "")
	p := New()
	p.HTTPClient = srv.Client()
	snap, err := p.Fetch(context.Background(), core.AccountConfig{
		ID: "antigravity-free", Provider: "antigravity",
		ProviderPaths: map[string]string{"config_dir": configDir},
		RuntimeHints:  map[string]string{"quota_endpoint": srv.URL + "/v1internal"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if snap.Status == core.StatusAuth {
		t.Fatalf("status = auth, want Gemini quotas from fetchAvailableModels; msg=%s", snap.Message)
	}
	if m, ok := snap.Metrics["quota_gemini_5h"]; !ok || *m.Remaining != 25 {
		t.Errorf("quota_gemini_5h = %+v", m)
	}
	if m, ok := snap.Metrics["quota_gemini_weekly"]; !ok || *m.Remaining != 60 {
		t.Errorf("quota_gemini_weekly = %+v", m)
	}
}

func TestGeminiWeeklyDerivedFromFiveHour(t *testing.T) {
	snap := core.NewUsageSnapshot("antigravity", "a")
	reset := time.Now().Add(3 * time.Hour).UTC().Format(time.RFC3339)
	projectSnapshot(&snap, quotaPayload{
		Quota:      map[string]quotaBucketState{"gemini-5h": {RemainingFraction: frac(0.8), ResetTime: reset}},
		ReceivedAt: time.Now().UTC(),
	})
	wk, ok := snap.Metrics["quota_gemini_weekly"]
	if !ok || wk.Remaining == nil || *wk.Remaining != 80 || wk.Window != "7d" {
		t.Fatalf("quota_gemini_weekly = %+v, want derived 80%% lower bound", wk)
	}
	if _, hasReset := snap.Resets["quota_gemini_weekly"]; hasReset {
		t.Errorf("derived weekly should not invent a reset time")
	}
}

type roundTripFunc func(req *http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// TestMain keeps Fetch-based tests from writing reset memory into the real
// state directory.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "agentusage-antigravity-test")
	if err == nil {
		os.Setenv("XDG_STATE_HOME", dir)
	}
	code := m.Run()
	if dir != "" {
		os.RemoveAll(dir)
	}
	os.Exit(code)
}

func TestWeeklyResetMemory(t *testing.T) {
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "acct-weekly-reset.json")
	weekly := now.Add(3 * 24 * time.Hour)

	newSnap := func() core.UsageSnapshot {
		s := core.NewUsageSnapshot("antigravity", "acct")
		s.Metrics["quota_gemini_weekly"] = core.Metric{Remaining: core.Float64Ptr(80)}
		return s
	}

	// Reported reset is remembered.
	s1 := newSnap()
	s1.Resets["quota_gemini_weekly"] = weekly
	applyWeeklyResetMemory(&s1, path, now)

	// A later fetch without the reset gets it back.
	s2 := newSnap()
	applyWeeklyResetMemory(&s2, path, now.Add(time.Hour))
	if got := s2.Resets["quota_gemini_weekly"]; !got.Equal(weekly) {
		t.Fatalf("reset = %v, want %v", got, weekly)
	}

	// Once the remembered reset passes it is no longer shown.
	s3 := newSnap()
	applyWeeklyResetMemory(&s3, path, weekly.Add(time.Minute))
	if _, ok := s3.Resets["quota_gemini_weekly"]; ok {
		t.Fatal("stale reset should not be reused")
	}
	if s3.Diagnostics["gemini_weekly_reset"] == "" {
		t.Fatal("missing unknown-reset diagnostic")
	}
}

func TestBoxStatus(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Initialized: profile directory with no credentials.
	if err := os.MkdirAll(filepath.Join(dir, "zebra", ".gemini"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Ready: valid antigravity token.
	write("alpha/.gemini/antigravity-cli/antigravity-oauth-token", `{"token":{"access_token":"ya29.mock"}}`)
	// Authenticated: token file present but without an access token.
	write("gamma/.gemini/antigravity-cli/antigravity-oauth-token", `{}`)
	// Authenticated: legacy oauth file.
	write("beta/.gemini/oauth_creds.json", `{}`)
	// Authenticated: legacy gemini credentials.
	write("delta/.gemini/gemini-credentials.json", `{}`)

	for name, want := range map[string]string{
		"zebra": "Initialized",
		"alpha": "Ready",
		"gamma": "Authenticated",
		"beta":  "Authenticated",
		"delta": "Authenticated",
		"none":  "Initialized",
	} {
		if got := boxStatus(filepath.Join(dir, name)); got != want {
			t.Errorf("%s: status = %q, want %q", name, got, want)
		}
	}
}
