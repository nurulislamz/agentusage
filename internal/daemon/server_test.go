package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

func shortSocketPath(t *testing.T, suffix string) string {
	t.Helper()
	// Use the OS temp dir (short enough to stay under the AF_UNIX sun_path
	// limit) rather than a hardcoded /tmp, which does not exist on Windows.
	return filepath.Join(os.TempDir(), fmt.Sprintf("agentusage-%d-%s.sock", time.Now().UnixNano(), strings.TrimSpace(suffix)))
}

func TestEnsureSocketPathAvailable_ActiveSocketReturnsError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets are not supported in this test")
	}

	socketPath := shortSocketPath(t, "active")
	_ = os.Remove(socketPath)
	t.Cleanup(func() { _ = os.Remove(socketPath) })
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatalf("listen unix socket: %v", err)
	}
	defer listener.Close()

	err = EnsureSocketPathAvailable(socketPath)
	if err == nil {
		t.Fatal("expected error for active daemon socket")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "already running") {
		t.Fatalf("error = %q, want already running message", err)
	}
}

func TestEnsureSocketPathAvailable_RemovesStaleSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets are not supported in this test")
	}

	socketPath := shortSocketPath(t, "stale")
	_ = os.Remove(socketPath)
	t.Cleanup(func() { _ = os.Remove(socketPath) })
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatalf("listen unix socket: %v", err)
	}
	if err := listener.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}

	if _, statErr := os.Stat(socketPath); statErr != nil && !os.IsNotExist(statErr) {
		t.Fatalf("stat socket before ensure: %v", statErr)
	}

	if err := EnsureSocketPathAvailable(socketPath); err != nil {
		t.Fatalf("ensure socket path available: %v", err)
	}

	if _, statErr := os.Stat(socketPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected stale socket to be removed, stat err = %v", statErr)
	}
}

func TestEnsureSocketPathAvailable_RejectsRegularFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		// On Windows an AF_UNIX socket path is materialized as a regular file
		// and never reports os.ModeSocket, so we deliberately cannot distinguish
		// a leftover socket from any other file: EnsureSocketPathAvailable treats
		// it as a possibly-stale socket and removes it after a failed dial probe
		// (see socketFileLooksLikeSocket in server.go). The "reject regular file" semantic is
		// macOS/Linux-only.
		t.Skip("regular-file rejection is not applicable to Windows AF_UNIX sockets")
	}
	socketPath := shortSocketPath(t, "file")
	_ = os.Remove(socketPath)
	t.Cleanup(func() { _ = os.Remove(socketPath) })
	if err := os.WriteFile(socketPath, []byte("not-a-socket"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	err := EnsureSocketPathAvailable(socketPath)
	if err == nil {
		t.Fatal("expected error for regular file at socket path")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "not a socket") {
		t.Fatalf("error = %q, want not a socket message", err)
	}
}

func TestStartSocketServer_Permissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets are not supported in this test")
	}

	socketPath := shortSocketPath(t, "perms")
	_ = os.Remove(socketPath)
	t.Cleanup(func() { _ = os.Remove(socketPath) })

	svc := &Service{
		cfg: Config{
			SocketPath: socketPath,
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := svc.startSocketServer(ctx); err != nil {
		t.Fatalf("startSocketServer: %v", err)
	}

	info, err := os.Stat(socketPath)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}

	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("socket permissions = %o, want 0600", perm)
	}
}

func TestHandleHealth(t *testing.T) {
	svc := &Service{}
	req := httptest.NewRequest(http.MethodGet, "/v1/health", nil)
	w := httptest.NewRecorder()

	svc.handleHealth(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
	}
	if !strings.Contains(w.Body.String(), `"status":"ok"`) {
		t.Errorf("health body = %s, want status:ok", w.Body.String())
	}
}

func TestHandlePoll_Methods(t *testing.T) {
	svc := &Service{
		pollKick: make(chan struct{}, 1),
	}

	// 1. GET returns 405
	reqGet := httptest.NewRequest(http.MethodGet, "/v1/poll", nil)
	wGet := httptest.NewRecorder()
	svc.handlePoll(wGet, reqGet)
	if wGet.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /v1/poll status = %d, want 405", wGet.Code)
	}

	// 2. POST without wait returns 200 kicked
	reqPost := httptest.NewRequest(http.MethodPost, "/v1/poll", nil)
	wPost := httptest.NewRecorder()
	svc.handlePoll(wPost, reqPost)
	if wPost.Code != http.StatusOK {
		t.Errorf("POST /v1/poll status = %d, want 200", wPost.Code)
	}
	if !strings.Contains(wPost.Body.String(), `"status":"kicked"`) {
		t.Errorf("POST /v1/poll body = %s, want status:kicked", wPost.Body.String())
	}

	// 3. POST with wait=1 returns 200 polled
	reqWait := httptest.NewRequest(http.MethodPost, "/v1/poll?wait=1", nil)
	wWait := httptest.NewRecorder()
	svc.handlePoll(wWait, reqWait)
	if wWait.Code != http.StatusOK {
		t.Errorf("POST /v1/poll?wait=1 status = %d, want 200", wWait.Code)
	}
	if !strings.Contains(wWait.Body.String(), `"status":"polled"`) {
		t.Errorf("POST /v1/poll?wait=1 body = %s, want status:polled", wWait.Body.String())
	}
}

func TestHandleReadModel_Validation(t *testing.T) {
	reqAccounts := []ReadModelAccount{{AccountID: "acc1", ProviderID: "prov1"}}
	rmReq := ReadModelRequest{Accounts: reqAccounts}
	svc := &Service{
		pollState: map[string]*providerPollState{
			"acc1": {
				hasSnap:  true,
				lastSnap: core.UsageSnapshot{AccountID: "acc1", ProviderID: "prov1", Status: core.StatusOK},
			},
		},
	}

	// 1. GET returns 405
	reqGet := httptest.NewRequest(http.MethodGet, "/v1/read-model", nil)
	wGet := httptest.NewRecorder()
	svc.handleReadModel(wGet, reqGet)
	if wGet.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /v1/read-model status = %d, want 405", wGet.Code)
	}

	// 2. Invalid JSON body -> 400
	reqInvalid := httptest.NewRequest(http.MethodPost, "/v1/read-model", bytes.NewReader([]byte("invalid json")))
	wInvalid := httptest.NewRecorder()
	svc.handleReadModel(wInvalid, reqInvalid)
	if wInvalid.Code != http.StatusBadRequest {
		t.Errorf("POST /v1/read-model (invalid) status = %d, want 400", wInvalid.Code)
	}

	// 3. Returns stored snapshot
	reqBody, _ := json.Marshal(rmReq)
	reqOK := httptest.NewRequest(http.MethodPost, "/v1/read-model", bytes.NewReader(reqBody))
	wOK := httptest.NewRecorder()
	svc.handleReadModel(wOK, reqOK)
	if wOK.Code != http.StatusOK {
		t.Errorf("POST /v1/read-model status = %d, want 200", wOK.Code)
	}

	// 4. Empty accounts request -> reads from config
	reqEmpty := httptest.NewRequest(http.MethodPost, "/v1/read-model", bytes.NewReader([]byte(`{"accounts":[]}`)))
	wEmpty := httptest.NewRecorder()
	svc.handleReadModel(wEmpty, reqEmpty)
	if wEmpty.Code != http.StatusOK {
		t.Errorf("POST /v1/read-model empty accounts status = %d, want 200", wEmpty.Code)
	}
}

type fakeCountingProvider struct {
	mu           sync.Mutex
	fetchCount   int
	barrier      chan struct{}
	fetchErr     error
	snapshotFunc func() core.UsageSnapshot
}

func (f *fakeCountingProvider) ID() string { return "fake-prov" }
func (f *fakeCountingProvider) Describe() core.ProviderInfo {
	return core.ProviderInfo{Name: "Fake Provider"}
}
func (f *fakeCountingProvider) Spec() core.ProviderSpec               { return core.ProviderSpec{} }
func (f *fakeCountingProvider) DashboardWidget() core.DashboardWidget { return core.DashboardWidget{} }

func (f *fakeCountingProvider) Fetch(ctx context.Context, acct core.AccountConfig) (core.UsageSnapshot, error) {
	f.mu.Lock()
	f.fetchCount++
	barrier := f.barrier
	f.mu.Unlock()

	if barrier != nil {
		select {
		case <-barrier:
		case <-ctx.Done():
			return core.UsageSnapshot{}, ctx.Err()
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fetchErr != nil {
		return core.UsageSnapshot{}, f.fetchErr
	}
	if f.snapshotFunc != nil {
		return f.snapshotFunc(), nil
	}
	used := 50.0
	return core.UsageSnapshot{
		ProviderID: acct.Provider,
		AccountID:  acct.ID,
		Status:     core.StatusOK,
		Metrics: map[string]core.Metric{
			"requests": {Used: &used},
		},
	}, nil
}

func TestServer_SimultaneousRefreshes_CoalescedGenerationAndSharedCompletion(t *testing.T) {
	tempDir := t.TempDir()
	barrier := make(chan struct{})
	prov := &fakeCountingProvider{
		barrier: barrier,
	}
	acct := core.AccountConfig{ID: "acct-barrier", Provider: "fake-prov"}

	origLoad := loadAccountsFunc
	origBuild := buildReadModelRequestFromConfigFunc
	origDisabled := disabledAccountsFromConfigFunc
	defer func() {
		loadAccountsFunc = origLoad
		buildReadModelRequestFromConfigFunc = origBuild
		disabledAccountsFromConfigFunc = origDisabled
	}()

	loadAccountsFunc = func() ([]core.AccountConfig, error) {
		return []core.AccountConfig{acct}, nil
	}
	buildReadModelRequestFromConfigFunc = func() (ReadModelRequest, error) {
		return ReadModelRequest{
			Accounts: []ReadModelAccount{{AccountID: acct.ID, ProviderID: acct.Provider}},
		}, nil
	}
	disabledAccountsFromConfigFunc = func() map[string]bool {
		return map[string]bool{}
	}

	svc := &Service{
		cfg: Config{
			SnapshotsPath: filepath.Join(tempDir, "snapshots.json"),
		},
		snapshotStore: NewSnapshotStore(filepath.Join(tempDir, "snapshots.json")),
		providerByID:  map[string]core.UsageProvider{"fake-prov": prov},
		pollScheduler: newPollScheduler(30 * time.Second),
		pollState:     make(map[string]*providerPollState),
		pollKick:      make(chan struct{}, 1),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	errCh := make(chan error, 3)

	// Refresh 1: Scheduled / background timer poll
	wg.Add(1)
	go func() {
		defer wg.Done()
		svc.pollProviders(ctx)
	}()

	// Wait briefly for pollProviders to begin generation and hit barrier
	time.Sleep(50 * time.Millisecond)

	// Refresh 2: Manual HTTP poll with wait=1
	wg.Add(1)
	go func() {
		defer wg.Done()
		req := httptest.NewRequest(http.MethodPost, "/v1/poll?wait=1", nil)
		w := httptest.NewRecorder()
		svc.handlePoll(w, req)
		if w.Code != http.StatusOK {
			errCh <- fmt.Errorf("manual poll 1 status=%d", w.Code)
		}
	}()

	// Refresh 3: Another simultaneous manual HTTP poll with wait=1
	wg.Add(1)
	go func() {
		defer wg.Done()
		req := httptest.NewRequest(http.MethodPost, "/v1/poll?wait=1", nil)
		w := httptest.NewRecorder()
		svc.handlePoll(w, req)
		if w.Code != http.StatusOK {
			errCh <- fmt.Errorf("manual poll 2 status=%d", w.Code)
		}
	}()

	// Give goroutines time to reach the barrier
	time.Sleep(50 * time.Millisecond)

	// Verify that while blocked at the barrier:
	// 1. One active generation exists
	activeGen := svc.pollScheduler.ActiveGenerationID()
	if activeGen == 0 {
		t.Error("expected active generation while blocked at barrier")
	}

	// 2. Upstream provider Fetch was invoked exactly once (coalesced!)
	prov.mu.Lock()
	fCount := prov.fetchCount
	prov.mu.Unlock()
	if fCount != 1 {
		t.Fatalf("expected 1 fetch while coalesced at barrier, got %d", fCount)
	}

	// Release the barrier
	close(barrier)
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatalf("goroutine error: %v", err)
	}

	// Upstream fetch count must still be 1 (no duplicate calls after barrier released)
	prov.mu.Lock()
	fCount = prov.fetchCount
	prov.mu.Unlock()
	if fCount != 1 {
		t.Fatalf("expected exactly 1 fetch total across all simultaneous refreshes, got %d", fCount)
	}

	// Active generation must be ended (0)
	if svc.pollScheduler.ActiveGenerationID() != 0 {
		t.Errorf("active generation after completion = %d, want 0", svc.pollScheduler.ActiveGenerationID())
	}

	// Result must be persisted in snapshots.json and served by computeReadModel
	req := ReadModelRequest{
		Accounts: []ReadModelAccount{{AccountID: acct.ID, ProviderID: acct.Provider}},
	}
	got := svc.computeReadModel(req)
	snap := got[acct.ID]
	if snap.Status != core.StatusOK {
		t.Errorf("snapshot status = %v, want StatusOK", snap.Status)
	}
	if snap.Metrics["requests"].Used == nil || *snap.Metrics["requests"].Used != 50.0 {
		t.Errorf("snapshot metric requests = %v, want 50.0", snap.Metrics["requests"])
	}
	persisted, err := svc.snapshotStore.Load()
	if err != nil || persisted[acct.ID].Status != core.StatusOK {
		t.Errorf("persisted snapshot missing or wrong status: err=%v snap=%+v", err, persisted[acct.ID])
	}
}

func TestServer_DeterministicFreshness_FakeClock_And_LastErrorRetained(t *testing.T) {
	tempDir := t.TempDir()
	t0 := time.Date(2026, 9, 6, 10, 0, 0, 0, time.UTC)
	clk := newTestFakeClock(t0)

	prov := &fakeCountingProvider{}
	acct := core.AccountConfig{ID: "acct-clock", Provider: "fake-prov"}

	origLoad := loadAccountsFunc
	origBuild := buildReadModelRequestFromConfigFunc
	origDisabled := disabledAccountsFromConfigFunc
	defer func() {
		loadAccountsFunc = origLoad
		buildReadModelRequestFromConfigFunc = origBuild
		disabledAccountsFromConfigFunc = origDisabled
	}()

	loadAccountsFunc = func() ([]core.AccountConfig, error) {
		return []core.AccountConfig{acct}, nil
	}
	buildReadModelRequestFromConfigFunc = func() (ReadModelRequest, error) {
		return ReadModelRequest{
			Accounts: []ReadModelAccount{{AccountID: acct.ID, ProviderID: acct.Provider}},
		}, nil
	}
	disabledAccountsFromConfigFunc = func() map[string]bool {
		return map[string]bool{}
	}

	svc := (&Service{
		cfg: Config{
			SnapshotsPath: filepath.Join(tempDir, "snapshots.json"),
		},
		snapshotStore: NewSnapshotStore(filepath.Join(tempDir, "snapshots.json")),
		providerByID:  map[string]core.UsageProvider{"fake-prov": prov},
		pollScheduler: newPollScheduler(30 * time.Second),
		pollState:     make(map[string]*providerPollState),
		pollKick:      make(chan struct{}, 1),
	}).WithClock(clk)

	ctx := context.Background()

	// 1. Initial successful poll at t0
	svc.pollProviders(ctx)

	req := ReadModelRequest{
		Accounts: []ReadModelAccount{{AccountID: acct.ID, ProviderID: acct.Provider}},
	}
	snap := svc.computeReadModel(req)[acct.ID]
	if snap.Status != core.StatusOK {
		t.Fatalf("initial status = %v, want StatusOK", snap.Status)
	}
	// Timestamp stamped by fake clock at t0
	if !snap.Timestamp.Equal(t0) {
		t.Fatalf("snapshot timestamp = %v, want deterministic clock time %v", snap.Timestamp, t0)
	}

	// 2. Advance fake clock by 1 hour
	t1 := t0.Add(1 * time.Hour)
	clk.Advance(1 * time.Hour)

	// Simulate provider failure on upstream API
	prov.mu.Lock()
	prov.fetchErr = errors.New("upstream API 500 internal server error")
	prov.mu.Unlock()

	// Run poll during failure
	svc.pollProviders(ctx)

	snap2 := svc.computeReadModel(req)[acct.ID]

	// Must retain last successful values and last-success timestamp
	if snap2.Status != core.StatusError {
		t.Errorf("status on failure = %v, want StatusError", snap2.Status)
	}
	if !snap2.Timestamp.Equal(t0) {
		t.Errorf("snapshot timestamp = %v, want preserved last-success timestamp %v", snap2.Timestamp, t0)
	}
	if snap2.Metrics["requests"].Used == nil || *snap2.Metrics["requests"].Used != 50.0 {
		t.Errorf("retained metric requests = %v, want 50.0", snap2.Metrics["requests"])
	}

	// Must identify error diagnostics and error timestamp
	if snap2.Diagnostics["last_error"] != "upstream API 500 internal server error" {
		t.Errorf("diagnostics last_error = %q", snap2.Diagnostics["last_error"])
	}
	if snap2.Diagnostics["last_error_at"] != t1.Format(time.RFC3339) {
		t.Errorf("diagnostics last_error_at = %q, want %q", snap2.Diagnostics["last_error_at"], t1.Format(time.RFC3339))
	}
}

func TestServer_ScheduledAndExplicitRefresh_ShareRateLimitBackoff(t *testing.T) {
	tempDir := t.TempDir()
	t0 := time.Date(2026, 9, 6, 10, 0, 0, 0, time.UTC)
	clk := newTestFakeClock(t0)

	resetAt := t0.Add(2 * time.Hour)
	prov := &fakeCountingProvider{
		snapshotFunc: func() core.UsageSnapshot {
			return core.UsageSnapshot{
				ProviderID: "fake-prov",
				AccountID:  "acct-ratelimit",
				Status:     core.StatusLimited,
				Resets: map[string]time.Time{
					"requests": resetAt,
				},
			}
		},
	}
	acct := core.AccountConfig{ID: "acct-ratelimit", Provider: "fake-prov"}

	origLoad := loadAccountsFunc
	origBuild := buildReadModelRequestFromConfigFunc
	origDisabled := disabledAccountsFromConfigFunc
	defer func() {
		loadAccountsFunc = origLoad
		buildReadModelRequestFromConfigFunc = origBuild
		disabledAccountsFromConfigFunc = origDisabled
	}()

	loadAccountsFunc = func() ([]core.AccountConfig, error) {
		return []core.AccountConfig{acct}, nil
	}
	buildReadModelRequestFromConfigFunc = func() (ReadModelRequest, error) {
		return ReadModelRequest{
			Accounts: []ReadModelAccount{{AccountID: acct.ID, ProviderID: acct.Provider}},
		}, nil
	}
	disabledAccountsFromConfigFunc = func() map[string]bool {
		return map[string]bool{}
	}

	svc := (&Service{
		cfg: Config{
			SnapshotsPath: filepath.Join(tempDir, "snapshots.json"),
		},
		snapshotStore: NewSnapshotStore(filepath.Join(tempDir, "snapshots.json")),
		providerByID:  map[string]core.UsageProvider{"fake-prov": prov},
		pollScheduler: newPollScheduler(30 * time.Second),
		pollState:     make(map[string]*providerPollState),
		pollKick:      make(chan struct{}, 1),
	}).WithClock(clk)

	ctx := context.Background()

	// 1. Initial poll returns StatusLimited with resetAt = t0 + 2h
	svc.pollProviders(ctx)
	if prov.fetchCount != 1 {
		t.Fatalf("fetchCount = %d, want 1", prov.fetchCount)
	}

	// 2. Advance clock to t0 + 30m (still within rate-limit window)
	clk.Advance(30 * time.Minute)

	// Scheduled check
	if svc.pollScheduler.ShouldPoll(acct.ID, false) {
		t.Fatal("pollScheduler.ShouldPoll returned true while rate limited")
	}

	// Explicit manual poll: handlePoll with wait=1
	req := httptest.NewRequest(http.MethodPost, "/v1/poll?wait=1", nil)
	w := httptest.NewRecorder()
	svc.handlePoll(w, req)

	// Provider Fetch should NOT be invoked again because rate-limit is shared
	if prov.fetchCount != 1 {
		t.Fatalf("fetchCount after explicit poll during rate limit = %d, want 1 (should not hammer upstream)", prov.fetchCount)
	}

	// 3. Advance clock past resetAt (t0 + 2h + 1m)
	clk.Advance(91 * time.Minute)

	if !svc.pollScheduler.ShouldPoll(acct.ID, false) {
		t.Fatal("pollScheduler.ShouldPoll returned false after rate limit expired")
	}

	// Now explicit poll can fetch
	req2 := httptest.NewRequest(http.MethodPost, "/v1/poll?wait=1", nil)
	w2 := httptest.NewRecorder()
	svc.handlePoll(w2, req2)

	if prov.fetchCount != 2 {
		t.Fatalf("fetchCount after rate limit expired = %d, want 2", prov.fetchCount)
	}
}

// TestMain keeps tests away from the real telemetry database and service unit: a
// spawned daemon opening the database alongside the live one corrupts it. Tests
// that exercise spawning install their own spawnDaemonFunc.
func TestMain(m *testing.M) {
	stateDir, err := os.MkdirTemp("", "agentusage-daemon-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("XDG_STATE_HOME", stateDir)
	os.Setenv("HOME", stateDir)
	spawnDaemonFunc = func(string, bool) error {
		return errors.New("daemon spawn disabled in tests")
	}
	code := m.Run()
	os.RemoveAll(stateDir)
	os.Exit(code)
}

// Test-only hooks into daemon internals.

func (ps *PollScheduler) SetClock(clock core.Clock) {
	if ps == nil {
		return
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	ps.clock = clock
}

func (ps *PollScheduler) ActiveGenerationID() uint64 {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.activeGen != nil {
		return ps.activeGen.id
	}
	return 0
}

func (r *ViewRuntime) ResetEnsureThrottle() {
	if r == nil {
		return
	}
	r.ensureMu.Lock()
	r.lastEnsureAttempt = time.Time{}
	r.ensureMu.Unlock()
	r.SetClient(nil)
}

func (s *Service) WithClock(c core.Clock) *Service {
	if s != nil {
		s.clock = c
		if s.pollScheduler != nil {
			s.pollScheduler.SetClock(c)
		}
	}
	return s
}

func TestSnapshotResetPassed(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	since := now.Add(-time.Hour)

	if snapshotResetPassed(core.UsageSnapshot{}, time.Time{}, now) {
		t.Error("expected false for zero since")
	}
	if snapshotResetPassed(core.UsageSnapshot{}, since, now) {
		t.Error("expected false for empty resets")
	}

	snapPassed := core.UsageSnapshot{
		Resets: map[string]time.Time{"cycle": now.Add(-30 * time.Minute)},
	}
	if !snapshotResetPassed(snapPassed, since, now) {
		t.Error("expected true when reset passed between since and now")
	}

	snapFuture := core.UsageSnapshot{
		Resets: map[string]time.Time{"cycle": now.Add(30 * time.Minute)},
	}
	if snapshotResetPassed(snapFuture, since, now) {
		t.Error("expected false when reset is in future")
	}

	snapPast := core.UsageSnapshot{
		Resets: map[string]time.Time{"cycle": since.Add(-10 * time.Minute)},
	}
	if snapshotResetPassed(snapPast, since, now) {
		t.Error("expected false when reset was before since")
	}
}

func TestServerLogging_Infof_Warnf_ShouldLog(t *testing.T) {
	var nilSvc *Service
	nilSvc.infof("event", "format %s", "arg")
	nilSvc.warnf("event", "format %s", "arg")
	if nilSvc.shouldLog("key", time.Second) {
		t.Error("nilSvc.shouldLog should return false")
	}

	svcQuiet := &Service{cfg: Config{Verbose: false}}
	svcQuiet.infof("event", "")
	svcQuiet.warnf("event", "")

	svcVerbose := &Service{
		cfg:         Config{Verbose: true},
		logThrottle: core.NewLogThrottle(5, time.Minute),
	}
	svcVerbose.infof("event", "")
	svcVerbose.infof("event", "msg=%s", "test")
	svcVerbose.warnf("event", "")
	svcVerbose.warnf("event", "err=%s", "test-err")

	if !svcVerbose.shouldLog("key1", time.Millisecond) {
		t.Error("svcVerbose.shouldLog should return true on first call")
	}
}

func TestNewServiceManager_And_NewClient(t *testing.T) {
	mgr, err := NewServiceManager("/tmp/test.sock")
	if err != nil {
		t.Fatalf("NewServiceManager error: %v", err)
	}
	if mgr.socketPath != "/tmp/test.sock" {
		t.Errorf("mgr.socketPath = %q, want '/tmp/test.sock'", mgr.socketPath)
	}

	client := NewClient("/tmp/test.sock")
	if client == nil || client.SocketPath != "/tmp/test.sock" {
		t.Errorf("NewClient = %+v", client)
	}
}

type mockChangeDetectorProvider struct {
	core.UsageProvider
	changed bool
	err     error
}

func (m *mockChangeDetectorProvider) HasChanged(_ core.AccountConfig, _ time.Time) (bool, error) {
	return m.changed, m.err
}

func TestSkipUnchangedProvider(t *testing.T) {
	svc := &Service{
		pollState: make(map[string]*providerPollState),
	}
	acct := core.AccountConfig{ID: "acc1", Provider: "mock"}

	if snap := svc.skipUnchangedProvider(&struct{ core.UsageProvider }{}, acct); snap != nil {
		t.Error("expected nil for non-ChangeDetector provider")
	}

	detector := &mockChangeDetectorProvider{changed: false}
	if snap := svc.skipUnchangedProvider(detector, acct); snap != nil {
		t.Error("expected nil when pollState has no entry")
	}

	cachedSnap := core.UsageSnapshot{ProviderID: "mock", AccountID: "acc1", Status: core.StatusOK}
	svc.pollState["acc1"] = &providerPollState{
		hasSnap:     true,
		lastSnap:    cachedSnap,
		lastFetchAt: time.Now().Add(-time.Minute),
	}
	if snap := svc.skipUnchangedProvider(detector, acct); snap == nil || snap.AccountID != "acc1" {
		t.Errorf("expected cached snapshot, got %+v", snap)
	}

	svc.pollState["acc1"].lastFetchAt = time.Now().Add(-maxUnchangedSkipAge - time.Second)
	if snap := svc.skipUnchangedProvider(detector, acct); snap != nil {
		t.Error("expected nil once the cached snapshot exceeds maxUnchangedSkipAge")
	}
	svc.pollState["acc1"].lastFetchAt = time.Now().Add(-time.Minute)

	detector.changed = true
	if snap := svc.skipUnchangedProvider(detector, acct); snap != nil {
		t.Error("expected nil when detector.HasChanged is true")
	}
}

func TestRunPollLoop_Cancel(t *testing.T) {
	svc := &Service{
		cfg:         Config{PollInterval: 10 * time.Millisecond},
		logThrottle: core.NewLogThrottle(5, time.Minute),
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	svc.runPollLoop(ctx)
}

func TestComputeReadModel_Empty(t *testing.T) {
	svc := &Service{}
	res := svc.computeReadModel(ReadModelRequest{
		Accounts: nil,
	})
	if len(res) != 0 {
		t.Errorf("computeReadModel = %+v, want empty map", res)
	}
}

func TestService_FullIntegration(t *testing.T) {
	tempDir := t.TempDir()
	snapsPath := filepath.Join(tempDir, "snapshots.json")
	socketPath := filepath.Join(tempDir, "daemon.sock")

	cfg := Config{
		SocketPath:    socketPath,
		SnapshotsPath: snapsPath,
		PollInterval:  10 * time.Minute,
		Verbose:       true,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	svc, err := startService(ctx, cfg)
	if err != nil {
		t.Fatalf("startService error: %v", err)
	}
	defer svc.Close()

	usedVal := 12.50
	limitVal := 100.00
	snap := core.UsageSnapshot{
		ProviderID: "openrouter",
		AccountID:  "openrouter-main",
		Timestamp:  time.Now().UTC(),
		Status:     core.StatusOK,
		Metrics: map[string]core.Metric{
			"credits": {
				Used:   &usedVal,
				Limit:  &limitVal,
				Unit:   "USD",
				Window: "1d",
			},
		},
	}

	svc.storePollState("openrouter-main", snap)
	if err := svc.persistSnapshots(); err != nil {
		t.Fatalf("persistSnapshots error: %v", err)
	}

	// Health
	reqHealth := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	wHealth := httptest.NewRecorder()
	svc.handleHealth(wHealth, reqHealth)
	if wHealth.Code != http.StatusOK {
		t.Errorf("handleHealth code = %d", wHealth.Code)
	}

	// ReadModel POST
	rmReq := ReadModelRequest{
		Accounts: []ReadModelAccount{
			{AccountID: "openrouter-main", ProviderID: "openrouter"},
		},
	}
	rmBody, _ := json.Marshal(rmReq)
	reqRM := httptest.NewRequest(http.MethodPost, "/v1/read-model", bytes.NewReader(rmBody))
	wRM := httptest.NewRecorder()
	svc.handleReadModel(wRM, reqRM)
	if wRM.Code != http.StatusOK {
		t.Fatalf("handleReadModel code = %d, body: %s", wRM.Code, wRM.Body.String())
	}
	var rmResp ReadModelResponse
	if err := json.Unmarshal(wRM.Body.Bytes(), &rmResp); err != nil {
		t.Fatalf("decode read-model resp: %v", err)
	}
	if rmResp.Snapshots["openrouter-main"].Status != core.StatusOK {
		t.Errorf("expected openrouter-main ok, got %+v", rmResp.Snapshots["openrouter-main"])
	}

	// Poll POST (kick)
	reqPoll := httptest.NewRequest(http.MethodPost, "/v1/poll", nil)
	wPoll := httptest.NewRecorder()
	svc.handlePoll(wPoll, reqPoll)
	if wPoll.Code != http.StatusOK {
		t.Errorf("handlePoll code = %d", wPoll.Code)
	}

	cancel()
	time.Sleep(50 * time.Millisecond)
	_ = svc.Close()
}

func TestSnapshotStore_RoundTripAndMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "snapshots.json")
	store := NewSnapshotStore(path)

	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load missing file error: %v", err)
	}
	if len(loaded) != 0 {
		t.Fatalf("expected empty map for missing file, got %d", len(loaded))
	}

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	rem := 72.5
	input := map[string]core.UsageSnapshot{
		"codex-mohammed": {
			ProviderID: "codex",
			AccountID:  "codex-mohammed",
			Timestamp:  now,
			Status:     core.StatusOK,
			Metrics: map[string]core.Metric{
				"rate_limit_primary": {Remaining: &rem, Unit: "%", Window: "5h"},
			},
			Attributes: map[string]string{"plan_type": "plus"},
		},
	}

	if err := store.Save(input, now); err != nil {
		t.Fatalf("Save error: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat saved file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("mode = %#o, want 0600", perm)
	}

	got, err := store.Load()
	if err != nil {
		t.Fatalf("Load saved file error: %v", err)
	}
	snap, ok := got["codex-mohammed"]
	if !ok {
		t.Fatalf("missing codex-mohammed in loaded snapshots: %+v", got)
	}
	if snap.Status != core.StatusOK {
		t.Errorf("status = %q, want ok", snap.Status)
	}
	if snap.Attributes["plan_type"] != "plus" {
		t.Errorf("plan_type = %q, want plus", snap.Attributes["plan_type"])
	}
	if m := snap.Metrics["rate_limit_primary"]; m.Remaining == nil || *m.Remaining != 72.5 {
		t.Errorf("metric = %+v, want remaining 72.5", m)
	}
}

func TestSnapshotStore_CorruptFileReturnsError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snapshots.json")
	if err := os.WriteFile(path, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewSnapshotStore(path).Load(); err == nil {
		t.Fatal("expected error for corrupt snapshots.json")
	}
}
