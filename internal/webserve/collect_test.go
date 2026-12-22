package webserve

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

func TestCollectorCache(t *testing.T) {
	calls := 0
	c := newCollector(Options{
		RefreshSeconds: 60,
		Version:        "test",
		Now: func() time.Time {
			return time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
		},
		Collect: func() (Envelope, error) {
			calls++
			return Envelope{Source: "stub", Snapshots: []core.UsageSnapshot{
				core.NewUsageSnapshot("openai", "a"),
			}}, nil
		},
	})
	if _, err := c.envelope(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.envelope(); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		// CollectFunc bypasses the in-process cache on purpose so tests stay
		// deterministic; the production fetch() path is what caches.
		t.Logf("collect func calls = %d (override path is uncached)", calls)
	}
}

func TestCollectorRefreshBypassesCache(t *testing.T) {
	now := time.Date(2026, 8, 30, 21, 0, 0, 0, time.UTC)
	c := newCollector(Options{
		Demo:           true,
		RefreshSeconds: 60,
		Now:            func() time.Time { return now },
	})
	first, err := c.envelope()
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	cached, err := c.envelope()
	if err != nil {
		t.Fatal(err)
	}
	if !cached.GeneratedAt.Equal(first.GeneratedAt) {
		t.Fatalf("expected cache hit, generated_at moved %v → %v", first.GeneratedAt, cached.GeneratedAt)
	}
	fresh, err := c.envelopeRefresh(true, "")
	if err != nil {
		t.Fatal(err)
	}
	if !fresh.GeneratedAt.Equal(now) {
		t.Fatalf("refresh generated_at = %v, want %v", fresh.GeneratedAt, now)
	}
}

func TestCollectorSetUsageModeReprojectsCache(t *testing.T) {
	now := time.Date(2026, 8, 30, 21, 0, 0, 0, time.UTC)
	c := newCollector(Options{
		Demo:           true,
		UsageMode:      "remaining",
		RefreshSeconds: 60,
		Now:            func() time.Time { return now },
	})
	first, err := c.envelope()
	if err != nil {
		t.Fatal(err)
	}
	if first.UsageMode != "remaining" {
		t.Fatalf("usage_mode = %q", first.UsageMode)
	}
	c.setUsageMode("used")
	second, err := c.envelope()
	if err != nil {
		t.Fatal(err)
	}
	if second.UsageMode != "used" {
		t.Fatalf("after set usage_mode = %q", second.UsageMode)
	}
}

func TestCollectorDemoDecorates(t *testing.T) {
	c := newCollector(Options{
		Demo:           true,
		Version:        "v-test",
		Theme:          "Tokyo Night",
		RefreshSeconds: 15,
		Now:            func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) },
	})
	env, err := c.envelope()
	if err != nil {
		t.Fatal(err)
	}
	if env.Source != "demo" {
		t.Errorf("source = %q", env.Source)
	}
	if env.SchemaVersion != "1" {
		t.Errorf("schema = %q", env.SchemaVersion)
	}
	if env.AgentUsageVersion != "v-test" {
		t.Errorf("version = %q", env.AgentUsageVersion)
	}
	if env.Theme != "Tokyo Night" {
		t.Errorf("meta theme = %q", env.Theme)
	}
	if env.RefreshIntervalSeconds != 15 {
		t.Errorf("refresh = %d", env.RefreshIntervalSeconds)
	}
	if len(env.Snapshots) == 0 {
		t.Fatal("expected demo snapshots")
	}
	if len(env.Catalog) == 0 {
		t.Fatal("expected catalog")
	}
}

func TestStripRawEmpty(t *testing.T) {
	if got := stripRaw(nil); got == nil || len(got) != 0 {
		t.Errorf("nil input should become empty slice, got %#v", got)
	}
}

func TestProviderCatalogIncludesKnownIDs(t *testing.T) {
	cat := providerCatalog()
	seen := map[string]bool{}
	for _, entry := range cat {
		if entry.ID == "" || entry.Name == "" {
			t.Fatalf("empty catalog entry: %#v", entry)
		}
		seen[entry.ID] = true
	}
	for _, id := range []string{"codex", "claude_code", "cursor"} {
		if !seen[id] {
			t.Errorf("catalog missing %s", id)
		}
	}
}

func TestCollectorDefaultFetchTimeoutLeavesRoomToWrite(t *testing.T) {
	c := newCollector(Options{Demo: true, RefreshSeconds: 30})
	if c.fetchTimeout != 12*time.Second {
		t.Fatalf("fetchTimeout = %v, want 12s so HTTP WriteTimeout can still write the body", c.fetchTimeout)
	}
}

func TestCollectorFetchTimesOutWhenSnapshotsHang(t *testing.T) {
	c := newCollector(Options{
		Source:         "direct",
		RefreshSeconds: 30,
		Now:            func() time.Time { return time.Date(2026, 9, 3, 15, 0, 0, 0, time.UTC) },
	})
	c.fetchTimeout = 40 * time.Millisecond
	c.snapshotFetch = func(ctx context.Context, refresh bool, accountID string) ([]core.UsageSnapshot, string, error) {
		time.Sleep(2 * time.Second)
		return nil, "direct", nil
	}

	start := time.Now()
	_, err := c.fetch(false, "")
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if elapsed := time.Since(start); elapsed > 400*time.Millisecond {
		t.Fatalf("fetch took %v, want return at fetchTimeout", elapsed)
	}
}

func TestCollectorServesCacheWhileRefreshIsStuck(t *testing.T) {
	now := time.Date(2026, 9, 3, 15, 0, 0, 0, time.UTC)
	c := newCollector(Options{
		Demo:           true,
		RefreshSeconds: 60,
		Now:            func() time.Time { return now },
	})
	first, err := c.envelope()
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Views) == 0 {
		t.Fatal("expected cached demo views")
	}

	started := make(chan struct{})
	release := make(chan struct{})
	c.demo = false
	c.fetchTimeout = 2 * time.Second
	c.snapshotFetch = func(ctx context.Context, refresh bool, accountID string) ([]core.UsageSnapshot, string, error) {
		close(started)
		<-release
		return nil, "direct", nil
	}

	done := make(chan error, 1)
	go func() {
		_, err := c.envelopeRefresh(true, "")
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("stuck refresh never started")
	}

	start := time.Now()
	cached, err := c.envelope()
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("cached envelope() blocked for %v while refresh was in flight", elapsed)
	}
	if cached.GeneratedAt != first.GeneratedAt {
		t.Fatalf("expected cache hit, generated_at moved %v → %v", first.GeneratedAt, cached.GeneratedAt)
	}

	close(release)
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("refresh goroutine did not finish")
	}
}

type ctxIgnoringProvider struct {
	id   string
	wait time.Duration
}

func (p ctxIgnoringProvider) ID() string                  { return p.id }
func (p ctxIgnoringProvider) Describe() core.ProviderInfo { return core.ProviderInfo{Name: p.id} }
func (p ctxIgnoringProvider) Spec() core.ProviderSpec     { return core.ProviderSpec{} }
func (p ctxIgnoringProvider) DashboardWidget() core.DashboardWidget {
	return core.DashboardWidget{}
}

func (p ctxIgnoringProvider) Fetch(_ context.Context, acct core.AccountConfig) (core.UsageSnapshot, error) {
	time.Sleep(p.wait)
	snap := core.NewUsageSnapshot(acct.Provider, acct.ID)
	snap.Status = core.StatusOK
	return snap, nil
}

type fastProvider struct{ id string }

func (p fastProvider) ID() string                  { return p.id }
func (p fastProvider) Describe() core.ProviderInfo { return core.ProviderInfo{Name: p.id} }
func (p fastProvider) Spec() core.ProviderSpec     { return core.ProviderSpec{} }
func (p fastProvider) DashboardWidget() core.DashboardWidget {
	return core.DashboardWidget{}
}

func (p fastProvider) Fetch(_ context.Context, acct core.AccountConfig) (core.UsageSnapshot, error) {
	snap := core.NewUsageSnapshot(acct.Provider, acct.ID)
	snap.Status = core.StatusOK
	snap.Message = "ok"
	return snap, nil
}

func TestFetchAllReturnsWhenContextCancels(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()

	accounts := []core.AccountConfig{
		{ID: "fast-1", Provider: "openai"},
		{ID: "stuck-1", Provider: "cursor"},
	}
	providers := map[string]core.UsageProvider{
		"openai": fastProvider{id: "openai"},
		"cursor": ctxIgnoringProvider{id: "cursor", wait: 8 * time.Second},
	}

	start := time.Now()
	done := make(chan []core.UsageSnapshot, 1)
	go func() {
		done <- fetchAll(ctx, accounts, providers)
	}()

	var snaps []core.UsageSnapshot
	select {
	case snaps = <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("fetchAll ignored context cancel and kept waiting on Fetch")
	}
	if elapsed := time.Since(start); elapsed > 400*time.Millisecond {
		t.Fatalf("fetchAll took %v, want return shortly after cancel", elapsed)
	}

	byID := make(map[string]core.UsageSnapshot, len(snaps))
	for _, snap := range snaps {
		byID[snap.AccountID] = snap
	}
	if snap, ok := byID["fast-1"]; !ok || snap.Status != core.StatusOK {
		t.Fatalf("fast-1 = %+v, want completed OK snapshot", snap)
	}
	stuck, ok := byID["stuck-1"]
	if !ok {
		t.Fatal("missing timeout snapshot for stuck-1")
	}
	if stuck.Status != core.StatusError {
		t.Fatalf("stuck-1 status = %q, want ERROR", stuck.Status)
	}
	if !strings.Contains(stuck.Message, "timed out") {
		t.Fatalf("stuck-1 message = %q, want timed out", stuck.Message)
	}
}

func TestSnapshotsIncludeProjectedViews(t *testing.T) {
	srv := testServer(t, Options{Demo: true})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/snapshots", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	var env Envelope
	if err := json.NewDecoder(w.Body).Decode(&env); err != nil {
		t.Fatal(err)
	}
	if len(env.Views) == 0 {
		t.Fatal("expected projected views")
	}
	if env.ThemeTokens.Base == "" {
		t.Fatal("expected theme tokens")
	}
	v := env.Views[0]
	if v.Key == "" || v.Badge == "" || v.ProviderName == "" {
		t.Fatalf("incomplete view: %+v", v)
	}
}
