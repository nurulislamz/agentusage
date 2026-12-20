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
		// (see socket_windows.go). The "reject regular file" semantic is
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
func (f *fakeCountingProvider) DetailWidget() core.DetailWidget       { return core.DetailWidget{} }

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
