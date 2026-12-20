package openrouter

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

func TestFetch_ParsesCredits(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/auth/key":
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{
				"data": {
					"label": "test-key",
					"usage": 5.25,
					"limit": 100.00,
					"is_free_tier": false,
					"rate_limit": {
						"requests": 200,
						"interval": "10s"
					}
				}
			}`))
		case "/credits":
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{
				"data": {
					"total_credits": 100.0,
					"total_usage": 5.25,
					"remaining_balance": 94.75
				}
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	os.Setenv("TEST_OPENROUTER_KEY", "test-key")
	defer os.Unsetenv("TEST_OPENROUTER_KEY")

	p := New()
	acct := core.AccountConfig{
		ID:        "test-openrouter",
		Provider:  "openrouter",
		APIKeyEnv: "TEST_OPENROUTER_KEY",
		BaseURL:   server.URL,
	}

	snap, err := p.Fetch(context.Background(), acct)
	if err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}

	if snap.Status != core.StatusOK {
		t.Errorf("Status = %v, want OK", snap.Status)
	}

	credits, ok := snap.Metrics["credits"]
	if !ok {
		t.Fatal("missing credits metric")
	}
	if credits.Limit == nil || *credits.Limit != 100.00 {
		t.Errorf("credits limit = %v, want 100", credits.Limit)
	}
	if credits.Used == nil || *credits.Used != 5.25 {
		t.Errorf("credits used = %v, want 5.25", credits.Used)
	}
	if credits.Remaining == nil || *credits.Remaining != 94.75 {
		t.Errorf("credits remaining = %v, want 94.75", credits.Remaining)
	}

	rpm, ok := snap.Metrics["rpm"]
	if !ok {
		t.Fatal("missing rpm metric")
	}
	if rpm.Limit == nil || *rpm.Limit != 200 {
		t.Errorf("rpm limit = %v, want 200", rpm.Limit)
	}

	balance, ok := snap.Metrics["credit_balance"]
	if !ok {
		t.Fatal("missing credit_balance metric")
	}
	if balance.Remaining == nil || *balance.Remaining != 94.75 {
		t.Errorf("credit_balance remaining = %v, want 94.75", balance.Remaining)
	}
}

func TestFetch_TokenAuth(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if auth != "Bearer direct-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/auth/key":
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"data":{"label":"direct","usage":1.0,"limit":50.0,"is_free_tier":false,"rate_limit":{"requests":100,"interval":"10s"}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	p := New()
	acct := core.AccountConfig{
		ID:      "test-token",
		Token:   "direct-token",
		BaseURL: server.URL,
	}

	snap, err := p.Fetch(context.Background(), acct)
	if err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}

	if snap.Status != core.StatusOK {
		t.Errorf("Status = %v, want OK", snap.Status)
	}
}

func TestFetch_Unauthorized(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	os.Setenv("TEST_OR_KEY_BAD", "bad-key")
	defer os.Unsetenv("TEST_OR_KEY_BAD")

	p := New()
	acct := core.AccountConfig{
		ID:        "test-unauth",
		APIKeyEnv: "TEST_OR_KEY_BAD",
		BaseURL:   server.URL,
	}

	snap, err := p.Fetch(context.Background(), acct)
	if err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}

	if snap.Status != core.StatusAuth {
		t.Errorf("Status = %v, want auth", snap.Status)
	}
}

func TestFetch_RateLimitHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/auth/key":
			w.Header().Set("x-ratelimit-limit-requests", "200")
			w.Header().Set("x-ratelimit-remaining-requests", "150")
			w.Header().Set("x-ratelimit-reset-requests", "30s")
			w.Header().Set("x-ratelimit-limit-tokens", "40000")
			w.Header().Set("x-ratelimit-remaining-tokens", "35000")
			w.Header().Set("x-ratelimit-reset-tokens", "30s")

			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"data":{"label":"rl-test","usage":1.0,"limit":100.0,"is_free_tier":false,"rate_limit":{"requests":200,"interval":"10s"}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	os.Setenv("TEST_OR_KEY_RL", "test-key")
	defer os.Unsetenv("TEST_OR_KEY_RL")

	p := New()
	acct := core.AccountConfig{
		ID:        "test-ratelimit",
		Provider:  "openrouter",
		APIKeyEnv: "TEST_OR_KEY_RL",
		BaseURL:   server.URL,
	}

	snap, err := p.Fetch(context.Background(), acct)
	if err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}

	rpmHeaders, ok := snap.Metrics["rpm_headers"]
	if !ok {
		t.Fatal("missing rpm_headers metric")
	}
	if rpmHeaders.Limit == nil || *rpmHeaders.Limit != 200 {
		t.Errorf("rpm_headers limit = %v, want 200", rpmHeaders.Limit)
	}
	if rpmHeaders.Remaining == nil || *rpmHeaders.Remaining != 150 {
		t.Errorf("rpm_headers remaining = %v, want 150", rpmHeaders.Remaining)
	}

	tpmHeaders, ok := snap.Metrics["tpm_headers"]
	if !ok {
		t.Fatal("missing tpm_headers metric")
	}
	if tpmHeaders.Limit == nil || *tpmHeaders.Limit != 40000 {
		t.Errorf("tpm_headers limit = %v, want 40000", tpmHeaders.Limit)
	}
	if tpmHeaders.Remaining == nil || *tpmHeaders.Remaining != 35000 {
		t.Errorf("tpm_headers remaining = %v, want 35000", tpmHeaders.Remaining)
	}

	if _, ok := snap.Resets["rpm_headers_reset"]; !ok {
		t.Error("missing rpm_headers_reset in Resets")
	}
	if _, ok := snap.Resets["tpm_headers_reset"]; !ok {
		t.Error("missing tpm_headers_reset in Resets")
	}
}

func TestFetch_FreeTier(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/auth/key":
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"data":{"label":"free-key","usage":0.0,"limit":null,"is_free_tier":true,"rate_limit":{"requests":20,"interval":"10s"}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	os.Setenv("TEST_OR_KEY_FREE", "test-key")
	defer os.Unsetenv("TEST_OR_KEY_FREE")

	p := New()
	acct := core.AccountConfig{
		ID:        "test-free",
		Provider:  "openrouter",
		APIKeyEnv: "TEST_OR_KEY_FREE",
		BaseURL:   server.URL,
	}

	snap, err := p.Fetch(context.Background(), acct)
	if err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}

	if snap.Status != core.StatusOK {
		t.Errorf("Status = %v, want OK", snap.Status)
	}

	if snap.Raw["tier"] != "free" {
		t.Errorf("tier = %q, want free", snap.Raw["tier"])
	}

	credits, ok := snap.Metrics["credits"]
	if !ok {
		t.Fatal("missing credits metric")
	}
	if credits.Limit != nil {
		t.Errorf("credits limit = %v, want nil (unlimited)", credits.Limit)
	}

	rpm, ok := snap.Metrics["rpm"]
	if !ok {
		t.Fatal("missing rpm metric")
	}
	if rpm.Limit == nil || *rpm.Limit != 20 {
		t.Errorf("rpm limit = %v, want 20", rpm.Limit)
	}

	if !strings.Contains(snap.Message, "$0.0000") {
		t.Errorf("message = %q, want to contain $0.0000", snap.Message)
	}
}

func TestFetch_CurrentKeyRichData(t *testing.T) {
	limitReset := time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339)
	expiresAt := time.Now().UTC().Add(48 * time.Hour).Format(time.RFC3339)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/key":
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(fmt.Sprintf(`{"data":{
				"label":"mgmt-key",
				"usage":12.5,
				"limit":50.0,
				"limit_remaining":37.5,
				"usage_daily":1.25,
				"usage_weekly":6.5,
				"usage_monthly":12.5,
				"byok_usage":3.0,
				"byok_usage_inference":0.2,
				"byok_usage_daily":0.2,
				"byok_usage_weekly":0.9,
				"byok_usage_monthly":3.0,
				"is_free_tier":false,
				"is_management_key":true,
				"is_provisioning_key":false,
				"include_byok_in_limit":true,
				"limit_reset":"%s",
				"expires_at":"%s",
				"rate_limit":{"requests":240,"interval":"10s","note":"model-dependent"}
			}}`, limitReset, expiresAt)))
		case "/credits":
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"data":{"total_credits":50.0,"total_usage":12.5}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	os.Setenv("TEST_OR_KEY_RICH", "test-key")
	defer os.Unsetenv("TEST_OR_KEY_RICH")

	p := New()
	acct := core.AccountConfig{
		ID:        "test-rich-key",
		Provider:  "openrouter",
		APIKeyEnv: "TEST_OR_KEY_RICH",
		BaseURL:   server.URL,
	}

	snap, err := p.Fetch(context.Background(), acct)
	if err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}

	if snap.Status != core.StatusOK {
		t.Fatalf("Status = %v, want OK", snap.Status)
	}

	checkMetric := func(name string, want float64) {
		t.Helper()
		m, ok := snap.Metrics[name]
		if !ok || m.Used == nil {
			t.Fatalf("missing metric %s", name)
		}
		if math.Abs(*m.Used-want) > 0.0001 {
			t.Fatalf("%s = %v, want %v", name, *m.Used, want)
		}
	}

	checkMetric("usage_daily", 1.25)
	checkMetric("usage_weekly", 6.5)
	checkMetric("usage_monthly", 12.5)
	checkMetric("byok_usage", 3.0)
	checkMetric("byok_daily", 0.2)
	checkMetric("byok_weekly", 0.9)
	checkMetric("byok_monthly", 3.0)
	checkMetric("limit_remaining", 37.5)

	if got := snap.Raw["key_type"]; got != "management" {
		t.Fatalf("key_type = %q, want management", got)
	}
	if got := snap.Raw["rate_limit_note"]; got != "model-dependent" {
		t.Fatalf("rate_limit_note = %q, want model-dependent", got)
	}
	if _, ok := snap.Resets["limit_reset"]; !ok {
		t.Fatal("missing limit_reset in Resets")
	}
	if _, ok := snap.Resets["key_expires"]; !ok {
		t.Fatal("missing key_expires in Resets")
	}
}

func TestFetch_ManagementKeyLoadsKeysMetadata(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/key":
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"data":{
				"label":"sk-or-v1-mgr...abc",
				"usage":1.0,
				"limit":50.0,
				"is_free_tier":false,
				"is_management_key":true,
				"is_provisioning_key":true,
				"rate_limit":{"requests":240,"interval":"10s","note":"deprecated"}
			}}`))
		case "/credits":
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"data":{"total_credits":50.0,"total_usage":1.0}}`))
		case "/keys":
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"data":[
				{"hash":"1234567890abcdef","name":"Primary","label":"sk-or-v1-mgr...abc","disabled":false,"limit":50.0,"limit_remaining":49.0,"limit_reset":null,"include_byok_in_limit":false,"usage":1.0,"usage_daily":0.1,"usage_weekly":0.2,"usage_monthly":1.0,"byok_usage":0.0,"byok_usage_daily":0.0,"byok_usage_weekly":0.0,"byok_usage_monthly":0.0,"created_at":"2026-02-20T10:00:00Z","updated_at":"2026-02-20T10:30:00Z","expires_at":null},
				{"hash":"abcdef0123456789","name":"Secondary","label":"sk-or-v1-secondary","disabled":true,"limit":null,"limit_remaining":null,"limit_reset":null,"include_byok_in_limit":false,"usage":0.0,"usage_daily":0.0,"usage_weekly":0.0,"usage_monthly":0.0,"byok_usage":0.0,"byok_usage_daily":0.0,"byok_usage_weekly":0.0,"byok_usage_monthly":0.0,"created_at":"2026-02-19T10:00:00Z","updated_at":null,"expires_at":null}
			]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	os.Setenv("TEST_OR_KEY_KEYS_META", "test-key")
	defer os.Unsetenv("TEST_OR_KEY_KEYS_META")

	p := New()
	acct := core.AccountConfig{
		ID:        "test-keys-meta",
		Provider:  "openrouter",
		APIKeyEnv: "TEST_OR_KEY_KEYS_META",
		BaseURL:   server.URL,
	}

	snap, err := p.Fetch(context.Background(), acct)
	if err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}

	if got := snap.Raw["keys_total"]; got != "2" {
		t.Fatalf("keys_total = %q, want 2", got)
	}
	if got := snap.Raw["keys_active"]; got != "1" {
		t.Fatalf("keys_active = %q, want 1", got)
	}
	if got := snap.Raw["keys_disabled"]; got != "1" {
		t.Fatalf("keys_disabled = %q, want 1", got)
	}
	if got := snap.Raw["key_name"]; got != "Primary" {
		t.Fatalf("key_name = %q, want Primary", got)
	}
	if got := snap.Raw["key_disabled"]; got != "false" {
		t.Fatalf("key_disabled = %q, want false", got)
	}
	if got := snap.Raw["key_created_at"]; got == "" {
		t.Fatal("expected key_created_at")
	}

	if total := snap.Metrics["keys_total"]; total.Used == nil || *total.Used != 2 {
		t.Fatalf("keys_total metric = %v, want 2", total.Used)
	}
	if active := snap.Metrics["keys_active"]; active.Used == nil || *active.Used != 1 {
		t.Fatalf("keys_active metric = %v, want 1", active.Used)
	}
	if disabled := snap.Metrics["keys_disabled"]; disabled.Used == nil || *disabled.Used != 1 {
		t.Fatalf("keys_disabled metric = %v, want 1", disabled.Used)
	}
}
