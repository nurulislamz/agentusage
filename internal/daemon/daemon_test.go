package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers"
	"github.com/nurulislamz/agentusage/internal/version"
)

// TestMain keeps tests away from the real state directory, service and daemon.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "agentusage-daemon-test-")
	if err != nil {
		panic(err)
	}
	for _, name := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME"} {
		os.Setenv(name, home)
	}
	os.Unsetenv("AGENTUSAGE_TELEMETRY_SOCKET")
	spawnDaemonFunc = func(string, bool) error { return errors.New("daemon spawn disabled in tests") }
	runCommand = func(name string, _ ...string) (string, error) { return "", fmt.Errorf("%s disabled in tests", name) }
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}

// swap sets *target for the duration of the test.
func swap[T any](t *testing.T, target *T, value T) {
	t.Helper()
	old := *target
	*target = value
	t.Cleanup(func() { *target = old })
}

func ptr(f float64) *float64 { return &f }

// --- accounts

func TestWithoutHidden(t *testing.T) {
	accounts := []core.AccountConfig{{ID: "openrouter"}, {ID: "codex-cli"}, {ID: "claude-code"}, {ID: ""}}
	got := withoutHidden(accounts, config.DashboardConfig{Providers: []config.DashboardProviderConfig{
		{AccountID: "codex-cli", Enabled: false}, {AccountID: "openrouter", Enabled: true},
	}})
	if len(got) != 2 || got[0].ID != "openrouter" || got[1].ID != "claude-code" {
		t.Fatalf("withoutHidden = %+v, want openrouter and claude-code", got)
	}
}

func TestResolveAccounts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".cursor"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, autoDetect := range []bool{false, true} {
		cfg := config.DefaultConfig()
		cfg.AutoDetect = autoDetect
		cfg.Accounts = []core.AccountConfig{{ID: "mine", Provider: "codex"}}
		ids := map[string]bool{}
		for _, acct := range ResolveAccounts(&cfg) {
			ids[acct.ID] = true
		}
		if !ids["mine"] || ids["cursor"] != autoDetect {
			t.Errorf("autoDetect=%v: accounts = %v", autoDetect, ids)
		}
	}
	saved, err := config.Load()
	if err != nil || len(saved.AutoDetectedAccounts) == 0 {
		t.Errorf("detected accounts were not saved: %+v, %v", saved.AutoDetectedAccounts, err)
	}
}

func TestSameAccounts(t *testing.T) {
	a := core.AccountConfig{ID: "a", ProviderPaths: map[string]string{"x": "1", "y": "2"}}
	b := core.AccountConfig{ID: "b", Provider: "p"}
	moved := core.AccountConfig{ID: "a", ProviderPaths: map[string]string{"x": "1", "y": "3"}}
	if !sameAccounts([]core.AccountConfig{a, b}, []core.AccountConfig{b, a}) {
		t.Error("order should not matter")
	}
	if sameAccounts([]core.AccountConfig{a}, []core.AccountConfig{moved}) || sameAccounts([]core.AccountConfig{a}, nil) {
		t.Error("different accounts reported as the same")
	}
}

func TestResolveSocketPath(t *testing.T) {
	if got := ResolveSocketPath(); !strings.HasSuffix(got, "telemetry.sock") {
		t.Errorf("default socket = %q", got)
	}
	t.Setenv("AGENTUSAGE_TELEMETRY_SOCKET", " /tmp/custom.sock ")
	if got := ResolveSocketPath(); got != "/tmp/custom.sock" {
		t.Errorf("socket = %q, want the environment override", got)
	}
}

func TestSnapshotsHaveUsableData(t *testing.T) {
	for name, tc := range map[string]struct {
		snap core.UsageSnapshot
		want bool
	}{
		"unknown": {core.UsageSnapshot{Status: core.StatusUnknown}, false},
		"error":   {core.UsageSnapshot{Status: core.StatusError}, true},
		"metrics": {core.UsageSnapshot{Status: core.StatusUnknown, Metrics: map[string]core.Metric{"m": {}}}, true},
	} {
		if got := SnapshotsHaveUsableData(map[string]core.UsageSnapshot{"a": tc.snap}); got != tc.want {
			t.Errorf("%s = %v, want %v", name, got, tc.want)
		}
	}
}

// --- client

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// handlerClient is a client whose requests go straight to h.
func handlerClient(h http.Handler) *Client {
	return NewClientWithTransport("/tmp/mock.sock", roundTrip(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Result(), nil
	}))
}

func TestClientRequests(t *testing.T) {
	ctx := context.Background()
	var got string
	client := handlerClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Method + " " + r.URL.RequestURI()
		fmt.Fprint(w, `{"status":"ok","daemon_version":"1.2.3","snapshots":{"acc1":{"provider_id":"p"}}}`)
	}))
	expect := func(want string, err error) {
		t.Helper()
		if err != nil || got != want {
			t.Errorf("request = %q (err %v), want %q", got, err, want)
		}
	}
	health, err := client.HealthInfo(ctx)
	expect("GET /healthz", err)
	if health.DaemonVersion != "1.2.3" {
		t.Errorf("health = %+v", health)
	}
	snaps, err := client.ReadModel(ctx)
	expect("POST /v1/read-model", err)
	if snaps["acc1"].ProviderID != "p" {
		t.Errorf("snapshots = %+v", snaps)
	}
	expect("POST /v1/poll?wait=1", client.RequestPollWait(ctx, "", false))
	expect("POST /v1/poll?account_id=a+b&force=1&wait=1", client.RequestPollWait(ctx, "a b", true))

	client = handlerClient(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "boom", 500) }))
	if err := client.RequestPollWait(ctx, "", false); err == nil || !strings.Contains(err.Error(), "HTTP 500: boom") {
		t.Errorf("error = %v, want the status and body", err)
	}
}

func TestSnapshotFingerprint(t *testing.T) {
	ts := time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC)
	base := map[string]core.UsageSnapshot{"a": {Timestamp: ts}, "b": {Timestamp: ts}}
	if snapshotFingerprint(nil) != "" || snapshotFingerprint(base) != snapshotFingerprint(core.DeepCloneSnapshots(base)) {
		t.Error("fingerprint should be empty for no snapshots and stable for equal ones")
	}
	for name, other := range map[string]map[string]core.UsageSnapshot{
		"timestamp": {"a": {Timestamp: ts.Add(time.Second)}, "b": {Timestamp: ts}},
		"key":       {"a": {Timestamp: ts}, "c": {Timestamp: ts}},
		"metrics":   {"a": {Timestamp: ts, Metrics: map[string]core.Metric{"m": {}}}, "b": {Timestamp: ts}},
	} {
		if snapshotFingerprint(other) == snapshotFingerprint(base) {
			t.Errorf("fingerprint ignores a changed %s", name)
		}
	}
}

func TestViewRuntime_KeepsLastGoodSnapshotsWhenDaemonGoesAway(t *testing.T) {
	online := true
	client := NewClientWithTransport("/tmp/mock.sock", roundTrip(func(*http.Request) (*http.Response, error) {
		if !online {
			return nil, errors.New("connection refused")
		}
		rec := httptest.NewRecorder()
		writeJSON(rec, ReadModelResponse{Snapshots: map[string]core.UsageSnapshot{
			"acc1": {AccountID: "acc1", Status: core.StatusOK, Metrics: map[string]core.Metric{"requests": {Used: ptr(42)}}},
		}})
		return rec.Result(), nil
	}))
	rt := NewViewRuntime(filepath.Join(t.TempDir(), "none.sock"), false)
	rt.SetClient(client)
	if frame := rt.Refresh(context.Background(), ""); len(frame.Snapshots) != 1 || rt.State().Status != DaemonRunning {
		t.Fatalf("online: frame = %+v, state = %+v", frame, rt.State())
	}
	online = false
	frame := rt.Read(context.Background())
	if used := frame.Snapshots["acc1"].Metrics["requests"].Used; used == nil || *used != 42 {
		t.Fatalf("offline frame = %+v, want the last good snapshot", frame)
	}
	if rt.State().Status != DaemonError {
		t.Fatalf("offline state = %+v, want an error", rt.State())
	}
}

func TestViewRuntime_ColdStart(t *testing.T) {
	rt := NewViewRuntime(filepath.Join(t.TempDir(), "none.sock"), false)
	if st := rt.State(); st.Status != DaemonConnecting {
		t.Fatalf("initial state = %+v", st)
	}
	if frame := rt.Read(context.Background()); len(frame.Snapshots) != 0 || rt.State().Status != DaemonError {
		t.Fatalf("frame = %+v, state = %+v", frame, rt.State())
	}
}

func TestStartBroadcaster_SendsStateAndOnlyChangedFrames(t *testing.T) {
	var reads atomic.Int32
	rt := NewViewRuntime("/tmp/mock.sock", false)
	rt.SetClient(handlerClient(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		writeJSON(w, ReadModelResponse{Snapshots: map[string]core.UsageSnapshot{"a": {Status: core.StatusOK}}})
	})))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var frames atomic.Int32
	twice := make(chan struct{})
	StartBroadcaster(ctx, rt, time.Second, func(SnapshotFrame) { frames.Add(1) }, func(DaemonState) {
		if reads.Load() == 2 {
			cancel()
			close(twice)
		}
	})
	select {
	case <-twice:
	case <-time.After(5 * time.Second):
		t.Fatal("no second read")
	}
	if got := frames.Load(); got != 1 {
		t.Errorf("frames = %d, want 1 for unchanged data", got)
	}
}

// --- polling

type fakeProvider struct {
	core.UsageProvider
	mu      sync.Mutex
	fetches int
	fetch   func() (core.UsageSnapshot, error)
}

func (p *fakeProvider) Fetch(context.Context, core.AccountConfig) (core.UsageSnapshot, error) {
	p.mu.Lock()
	p.fetches++
	p.mu.Unlock()
	return p.fetch()
}

func (p *fakeProvider) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.fetches
}

// localProvider also reports whether its files changed.
type localProvider struct {
	*fakeProvider
	changed bool
}

func (p *localProvider) HasChanged(core.AccountConfig, time.Time) (bool, error) {
	return p.changed, nil
}

func okSnapshot() (core.UsageSnapshot, error) {
	return core.UsageSnapshot{ProviderID: "fake", AccountID: "acct", Status: core.StatusOK, Metrics: map[string]core.Metric{"requests": {Used: ptr(50)}}}, nil
}

// testService polls one account "acct" on a clock the test moves by hand.
func testService(t *testing.T, provider core.UsageProvider) (*Service, *time.Time) {
	t.Helper()
	swap(t, &loadAccountsFunc, func() ([]core.AccountConfig, error) {
		return []core.AccountConfig{{ID: "acct", Provider: "fake"}}, nil
	})
	s := newService(context.Background(), Config{SnapshotsPath: filepath.Join(t.TempDir(), "state", "snapshots.json"), PollInterval: 30 * time.Second})
	clock := time.Date(2026, 9, 6, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return clock }
	s.providerByID["fake"] = provider
	return s, &clock
}

func TestPoll_SimultaneousCallersShareOneFetch(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	provider := &fakeProvider{fetch: func() (core.UsageSnapshot, error) {
		close(started)
		<-release
		return okSnapshot()
	}}
	s, _ := testService(t, provider)
	client := handlerClient(s.handler())

	var wg sync.WaitGroup
	wg.Go(func() { s.poll(context.Background(), "", false, false) })
	<-started
	for range 2 {
		wg.Go(func() {
			if err := client.RequestPollWait(context.Background(), "", true); err != nil {
				t.Error(err)
			}
			if s.readModel()["acct"].Status != core.StatusOK {
				t.Error("poll returned before the shared fetch finished")
			}
		})
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if provider.count() != 1 {
		t.Fatalf("fetches = %d, want 1", provider.count())
	}
	saved, err := LoadSnapshots(s.cfg.SnapshotsPath)
	if err != nil || saved["acct"].Status != core.StatusOK {
		t.Errorf("saved = %+v, %v", saved, err)
	}
}

func TestPoll_ErrorKeepsLastGoodNumbers(t *testing.T) {
	failWith := map[string]func() (core.UsageSnapshot, error){
		"error": func() (core.UsageSnapshot, error) { return core.UsageSnapshot{}, errors.New("upstream 500") },
		"error status": func() (core.UsageSnapshot, error) {
			return core.UsageSnapshot{Status: core.StatusError, Message: "upstream 500"}, nil
		},
	}
	for name, fail := range failWith {
		t.Run(name, func(t *testing.T) {
			provider := &fakeProvider{fetch: okSnapshot}
			s, clock := testService(t, provider)
			t0 := *clock
			s.poll(context.Background(), "", false, false)
			*clock = t0.Add(time.Hour)
			provider.fetch = fail
			s.poll(context.Background(), "", false, false)

			snap := s.readModel()["acct"]
			if snap.Status != core.StatusError || snap.Message != "upstream 500" || !snap.Timestamp.Equal(t0) {
				t.Errorf("snapshot = %+v, want an error with the old timestamp", snap)
			}
			if used := snap.Metrics["requests"].Used; used == nil || *used != 50 {
				t.Errorf("metrics = %+v, want the last good ones", snap.Metrics)
			}
			if snap.Diagnostics["last_error"] != "upstream 500" || snap.Diagnostics["last_error_at"] != clock.Format(time.RFC3339) {
				t.Errorf("diagnostics = %v", snap.Diagnostics)
			}
		})
	}
}

func TestPoll_RateLimitPausesScheduledAndManualPolls(t *testing.T) {
	provider := &fakeProvider{}
	s, clock := testService(t, provider)
	resetAt := clock.Add(90 * time.Minute)
	provider.fetch = func() (core.UsageSnapshot, error) {
		return core.UsageSnapshot{Status: core.StatusLimited, Resets: map[string]time.Time{"requests": resetAt}}, nil
	}
	ctx := context.Background()
	step := func(what string, want int) {
		t.Helper()
		if got := provider.count(); got != want {
			t.Fatalf("%s: fetches = %d, want %d", what, got, want)
		}
	}
	s.poll(ctx, "", false, false)
	step("first poll", 1)
	*clock = clock.Add(30 * time.Minute)
	s.poll(ctx, "", false, false)
	s.poll(ctx, "ACCT", true, false)
	step("while limited", 1)
	s.poll(ctx, "acct", true, true)
	step("forced", 2)
	*clock = clock.Add(61 * time.Minute)
	s.poll(ctx, "", false, false)
	step("after the reset", 3)
}

func TestPoll_IdleBackoffAndChangeDetection(t *testing.T) {
	provider := &localProvider{fakeProvider: &fakeProvider{fetch: okSnapshot}}
	s, clock := testService(t, provider)
	step := func(what string, advance time.Duration, want int) {
		t.Helper()
		*clock = clock.Add(advance)
		s.poll(context.Background(), "", false, false)
		if got := provider.count(); got != want {
			t.Fatalf("%s: fetches = %d, want %d", what, got, want)
		}
	}
	step("first poll", 0, 1)
	step("files unchanged", time.Minute, 1)
	provider.changed = true
	step("inside the interval", 10*time.Second, 1)
	step("files changed", time.Minute, 2)
	provider.changed = false
	step("snapshot too old to reuse", maxUnchangedSkipAge, 3)
}

func TestPoll_UnknownProvider(t *testing.T) {
	s, _ := testService(t, nil)
	delete(s.providerByID, "fake")
	s.poll(context.Background(), "", false, false)
	if snap := s.readModel()["acct"]; snap.Status != core.StatusError || !strings.Contains(snap.Message, "no provider adapter") {
		t.Errorf("snapshot = %+v", snap)
	}
}

func TestPollInterval(t *testing.T) {
	for _, tc := range []struct {
		base      time.Duration
		unchanged int
		local     bool
		want      time.Duration
	}{
		{time.Second, 0, false, 30 * time.Second},
		{time.Minute, 0, false, time.Minute},
		{30 * time.Second, 1, false, time.Minute},
		{30 * time.Second, 3, false, 4 * time.Minute},
		{30 * time.Second, 100, false, 8 * time.Minute},
		{time.Second, 2, true, time.Second},
		{time.Second, 3, true, 2 * time.Second},
		{time.Second, 6, true, 6 * time.Second},
		{time.Second, 11, true, 8 * time.Second},
		{time.Second, 21, true, 16 * time.Second},
	} {
		if got := pollInterval(tc.base, tc.unchanged, tc.local); got != tc.want {
			t.Errorf("pollInterval(%s, %d, %v) = %s, want %s", tc.base, tc.unchanged, tc.local, got, tc.want)
		}
	}
}

func TestResetTimes(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	since := now.Add(-time.Hour)
	for offset, want := range map[time.Duration]bool{-30 * time.Minute: true, 30 * time.Minute: false, -2 * time.Hour: false} {
		snap := core.UsageSnapshot{Resets: map[string]time.Time{"r": now.Add(offset)}}
		if got := resetPassed(snap, since, now); got != want {
			t.Errorf("resetPassed(%s) = %v, want %v", offset, got, want)
		}
	}
	snap := core.UsageSnapshot{Resets: map[string]time.Time{"billing_cycle": now, "usage_7d": now.Add(2 * time.Hour), "usage_5h": now.Add(time.Hour)}}
	if got := findResetBoundary(snap); !got.Equal(now.Add(time.Hour)) {
		t.Errorf("findResetBoundary = %s, want the 5h window", got)
	}
}

func TestChangeDetectors(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	detectors := map[string]core.ChangeDetector{}
	for _, provider := range providers.AllProviders() {
		detector, ok := provider.(core.ChangeDetector)
		if !ok {
			continue
		}
		detectors[provider.ID()] = detector
		acct := core.AccountConfig{ID: "test", Provider: provider.ID(),
			RuntimeHints:  map[string]string{"claude_dir": missing, "config_dir": missing, "sessions_dir": missing},
			ProviderPaths: map[string]string{"tracking_db": missing, "state_db": missing, "status_file": missing},
		}
		if changed, err := detector.HasChanged(acct, time.Now().Add(-time.Hour)); err != nil || changed {
			t.Errorf("%s without files: changed = %v, %v", provider.ID(), changed, err)
		}
	}
	for _, id := range []string{"claude_code", "cursor", "codex"} {
		if detectors[id] == nil {
			t.Errorf("%s should detect changes", id)
		}
	}
	acct := core.AccountConfig{RuntimeHints: map[string]string{"claude_dir": dir}}
	for offset, want := range map[time.Duration]bool{-time.Hour: true, time.Hour: false} {
		if changed, err := detectors["claude_code"].HasChanged(acct, time.Now().Add(offset)); err != nil || changed != want {
			t.Errorf("claude_code since %s = %v, %v, want %v", offset, changed, err, want)
		}
	}
}

// --- server

// socketPath is short enough for the AF_UNIX path limit, unlike t.TempDir.
func socketPath(t *testing.T) string {
	t.Helper()
	path := filepath.Join(os.TempDir(), fmt.Sprintf("agentusage-%d.sock", time.Now().UnixNano()))
	t.Cleanup(func() { os.Remove(path) })
	return path
}

func TestService_EndToEnd(t *testing.T) {
	path := socketPath(t)
	swap(t, &loadAccountsFunc, func() ([]core.AccountConfig, error) {
		return []core.AccountConfig{{ID: "acct", Provider: "gone"}, {ID: "saved", Provider: "p"}}, nil
	})
	snapshots := filepath.Join(t.TempDir(), "snapshots.json")
	payload, _ := json.Marshal(snapshotFile{Version: 1, Snapshots: map[string]core.UsageSnapshot{"saved": {AccountID: "saved", Status: core.StatusOK}}})
	if err := os.WriteFile(snapshots, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := Config{SocketPath: path, SnapshotsPath: snapshots, PollInterval: time.Hour}
	// Not polled yet: a restarted daemon serves what it saved.
	if snap := newService(ctx, cfg).readModel()["saved"]; snap.Status != core.StatusOK {
		t.Errorf("saved snapshot = %+v", snap)
	}
	stopped, err := startService(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("socket = %v, %v, want mode 0600", info, err)
	}
	client := NewClient(path)
	if health, err := client.HealthInfo(ctx); err != nil || !HealthCurrent(health) || health.Status != "ok" {
		t.Errorf("health = %+v, %v", health, err)
	}
	if err := client.RequestPollWait(ctx, "acct", false); err != nil {
		t.Error(err)
	}
	if snaps, err := client.ReadModel(ctx); err != nil || len(snaps) != 2 || snaps["acct"].Status != core.StatusError {
		t.Errorf("snapshots = %+v, %v", snaps, err)
	}
	if err := EnsureSocketPathAvailable(path); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Errorf("second daemon: error = %v", err)
	}
	if info, err := os.Stat(snapshots); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("snapshots file = %v, %v, want mode 0600", info, err)
	}
	cancel()
	<-stopped
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("socket still there after shutdown: %v", err)
	}
}

func TestHandler_RejectsWrongMethod(t *testing.T) {
	s, _ := testService(t, nil)
	for _, path := range []string{"/v1/poll", "/v1/read-model"} {
		rec := httptest.NewRecorder()
		s.handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET %s = %d", path, rec.Code)
		}
	}
}

func TestReadModel_UnpolledAccountIsUnknown(t *testing.T) {
	s, _ := testService(t, nil)
	if snap := s.readModel()["acct"]; snap.Status != core.StatusUnknown || snap.ProviderID != "fake" {
		t.Errorf("snapshot = %+v", snap)
	}
}

func TestEnsureSocketPathAvailable(t *testing.T) {
	stale := socketPath(t)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: stale, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	listener.Close()
	if err := EnsureSocketPathAvailable(stale); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale socket not removed: %v", err)
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := EnsureSocketPathAvailable(file); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Errorf("regular file: error = %v", err)
	}
}

func TestLoadSnapshots_MissingAndCorrupt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snapshots.json")
	if snaps, err := LoadSnapshots(path); err != nil || len(snaps) != 0 {
		t.Errorf("missing file = %v, %v", snaps, err)
	}
	if err := os.WriteFile(path, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSnapshots(path); err == nil {
		t.Error("expected an error for a corrupt file")
	}
}

// --- starting the daemon

func TestHealthCurrent(t *testing.T) {
	hash := ProviderRegistryHash()
	const release, dev = "v0.4.0", "v0.4.0-11-g0aa98a4-dirty"
	for _, tc := range []struct {
		name, binary, daemon, api, registry string
		want                                bool
	}{
		{"release needs the same version", release, "dev", APIVersion, hash, false},
		{"release with the same version", release, release, APIVersion, hash, true},
		{"release needs a registry hash", release, release, APIVersion, "", false},
		{"dev accepts another version", dev, "dev", APIVersion, hash, true},
		{"dev accepts a missing registry hash", dev, "dev", APIVersion, "", true},
		{"dev rejects another registry", dev, "dev", APIVersion, "other", false},
		{"dev rejects another API", dev, "dev", "v2", hash, false},
	} {
		swap(t, &version.Version, tc.binary)
		if got := HealthCurrent(HealthResponse{DaemonVersion: tc.daemon, APIVersion: tc.api, ProviderRegistry: tc.registry}); got != tc.want {
			t.Errorf("%s: got %v", tc.name, got)
		}
	}
}

func serveHealth(t *testing.T, path, daemonVersion string) {
	t.Helper()
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Error(err)
		return
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, HealthResponse{Status: "ok", DaemonVersion: daemonVersion, APIVersion: APIVersion, ProviderRegistry: ProviderRegistryHash()})
	})}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
}

func TestEnsureRunning(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	t.Run("already healthy", func(t *testing.T) {
		path := socketPath(t)
		serveHealth(t, path, version.Version)
		if client, err := EnsureRunning(ctx, path, false); err != nil || client.SocketPath != path {
			t.Errorf("client = %+v, %v", client, err)
		}
	})
	t.Run("outdated", func(t *testing.T) {
		swap(t, &version.Version, "v1.2.0")
		path := socketPath(t)
		serveHealth(t, path, "v0.1.0")
		client, err := EnsureRunning(ctx, path, false)
		if client != nil || !errors.Is(err, errOutdated) || classifyError(err).Status != DaemonOutdated {
			t.Errorf("client = %+v, %v", client, err)
		}
	})
	t.Run("spawns once needed", func(t *testing.T) {
		path := socketPath(t)
		var spawns atomic.Int32
		swap(t, &spawnDaemonFunc, func(string, bool) error {
			if spawns.Add(1) == 1 { // the second daemon would find the socket taken
				serveHealth(t, path, version.Version)
			}
			return nil
		})
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				if _, err := EnsureRunning(ctx, path, false); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if spawns.Load() == 0 {
			t.Error("daemon was not spawned")
		}
	})
	t.Run("starts the installed service", func(t *testing.T) {
		path := socketPath(t)
		m, err := NewServiceManager(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(m.unitPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(m.unitPath, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Remove(m.unitPath) })
		started := false
		swap(t, &runCommand, func(string, ...string) (string, error) {
			if !started {
				started = true
				serveHealth(t, path, version.Version)
			}
			return "", nil
		})
		if _, err := EnsureRunning(ctx, path, false); err != nil || !started {
			t.Errorf("started = %v, err = %v", started, err)
		}
	})
	t.Run("cannot start", func(t *testing.T) {
		if _, err := EnsureRunning(ctx, socketPath(t), false); err == nil || !strings.Contains(err.Error(), "spawn disabled") {
			t.Errorf("error = %v", err)
		}
		if _, err := EnsureRunning(ctx, " ", false); err == nil {
			t.Error("expected an error for an empty socket path")
		}
	})
}
