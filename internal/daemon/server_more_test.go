package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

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
