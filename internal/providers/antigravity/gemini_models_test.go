package antigravity

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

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
