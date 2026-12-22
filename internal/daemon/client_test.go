package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

func TestClient_HealthInfo(t *testing.T) {
	// 1. Unconfigured client
	var nilClient *Client
	if _, err := nilClient.HealthInfo(context.Background()); err == nil {
		t.Error("nilClient.HealthInfo should return error")
	}
	emptyClient := &Client{SocketPath: ""}
	if _, err := emptyClient.HealthInfo(context.Background()); err == nil {
		t.Error("emptyClient.HealthInfo should return error")
	}

	// 2. Success response
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(HealthResponse{
			Status:        "ok",
			DaemonVersion: "1.2.3",
			APIVersion:    "v1",
		})
	}))
	defer srv.Close()

	c := &Client{
		SocketPath: "/tmp/mock.sock",
	}

	// Direct handler test with RoundTripper mock
	mockTransport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		if req.URL.Path == "/healthz" {
			_ = json.NewEncoder(rec).Encode(HealthResponse{
				Status:        "ok",
				DaemonVersion: "1.2.3",
				APIVersion:    "v1",
			})
		} else {
			rec.WriteHeader(http.StatusNotFound)
		}
		return rec.Result(), nil
	})

	c.http = &http.Client{Transport: mockTransport}

	h, err := c.HealthInfo(context.Background())
	if err != nil {
		t.Fatalf("HealthInfo failed: %v", err)
	}
	if h.DaemonVersion != "1.2.3" || h.Status != "ok" {
		t.Errorf("HealthInfo = %+v, want status ok and version 1.2.3", h)
	}

	// Empty body returns status: ok
	emptyTransport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		rec.WriteHeader(http.StatusOK)
		return rec.Result(), nil
	})
	c.http = &http.Client{Transport: emptyTransport}
	hEmpty, err := c.HealthInfo(context.Background())
	if err != nil {
		t.Fatalf("HealthInfo on empty body: %v", err)
	}
	if hEmpty.Status != "ok" {
		t.Errorf("hEmpty.Status = %q, want 'ok'", hEmpty.Status)
	}

	// Error response
	errTransport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		rec.WriteHeader(http.StatusInternalServerError)
		return rec.Result(), nil
	})
	c.http = &http.Client{Transport: errTransport}
	if _, err := c.HealthInfo(context.Background()); err == nil {
		t.Error("expected error for 500 status in HealthInfo")
	}
}

func TestClient_ReadModel(t *testing.T) {
	mockTransport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		if req.URL.Path == "/v1/read-model" && req.Method == http.MethodPost {
			_ = json.NewEncoder(rec).Encode(ReadModelResponse{
				Snapshots: map[string]core.UsageSnapshot{
					"acc1": {ProviderID: "test-prov", AccountID: "acc1"},
				},
			})
		} else {
			rec.WriteHeader(http.StatusBadRequest)
		}
		return rec.Result(), nil
	})

	c := &Client{
		SocketPath: "/tmp/mock.sock",
		http:       &http.Client{Transport: mockTransport},
	}

	snaps, err := c.ReadModel(context.Background(), ReadModelRequest{
		Accounts: []ReadModelAccount{{ProviderID: "test-prov", AccountID: "acc1"}},
	})
	if err != nil {
		t.Fatalf("ReadModel failed: %v", err)
	}
	if len(snaps) != 1 || snaps["acc1"].ProviderID != "test-prov" {
		t.Errorf("ReadModel snapshots = %+v", snaps)
	}

	// Error path
	errTransport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		rec.WriteHeader(http.StatusInternalServerError)
		_, _ = rec.WriteString("internal read model crash")
		return rec.Result(), nil
	})
	c.http = &http.Client{Transport: errTransport}
	if _, err := c.ReadModel(context.Background(), ReadModelRequest{}); err == nil {
		t.Error("expected error for 500 status in ReadModel")
	}
}

func TestClient_RequestPollWait(t *testing.T) {
	var nilClient *Client
	if err := nilClient.RequestPollWait(context.Background(), "", false); err == nil {
		t.Error("nil client RequestPollWait should error")
	}

	var capturedQuery string
	c := &Client{
		SocketPath: "/tmp/mock.sock",
		http: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			capturedQuery = req.URL.RawQuery
			rec := httptest.NewRecorder()
			_, _ = rec.WriteString(`{"status":"kicked"}`)
			return rec.Result(), nil
		})},
	}
	for _, tc := range []struct {
		account string
		force   bool
		want    string
	}{
		{"", false, "wait=1"},
		{"", true, "force=1&wait=1"},
		{"acct-1", true, "account_id=acct-1&force=1&wait=1"},
	} {
		if err := c.RequestPollWait(context.Background(), tc.account, tc.force); err != nil {
			t.Fatalf("RequestPollWait(%q, %v): %v", tc.account, tc.force, err)
		}
		if capturedQuery != tc.want {
			t.Errorf("RequestPollWait(%q, %v) query = %q, want %q", tc.account, tc.force, capturedQuery, tc.want)
		}
	}

	c.http = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		rec.WriteHeader(http.StatusInternalServerError)
		_, _ = rec.WriteString("poll failed")
		return rec.Result(), nil
	})}
	if err := c.RequestPollWait(context.Background(), "", false); err == nil {
		t.Error("expected error for 500 status")
	}
}

type roundTripFunc func(req *http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestSnapshotFingerprint_Empty(t *testing.T) {
	fp := snapshotFingerprint(nil)
	if fp != "" {
		t.Fatalf("nil snapshots: got %q, want empty", fp)
	}

	fp = snapshotFingerprint(map[string]core.UsageSnapshot{})
	if fp != "" {
		t.Fatalf("empty snapshots: got %q, want empty", fp)
	}
}

func TestSnapshotFingerprint_Deterministic(t *testing.T) {
	ts := time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC)
	snaps := map[string]core.UsageSnapshot{
		"openai":    {Timestamp: ts},
		"anthropic": {Timestamp: ts.Add(time.Hour)},
	}

	fp1 := snapshotFingerprint(snaps)
	fp2 := snapshotFingerprint(snaps)
	if fp1 != fp2 {
		t.Fatalf("fingerprint not deterministic: %q != %q", fp1, fp2)
	}
}

func TestSnapshotFingerprint_DiffersOnTimestampChange(t *testing.T) {
	ts := time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC)
	snaps1 := map[string]core.UsageSnapshot{
		"openai": {Timestamp: ts},
	}
	snaps2 := map[string]core.UsageSnapshot{
		"openai": {Timestamp: ts.Add(time.Second)},
	}

	fp1 := snapshotFingerprint(snaps1)
	fp2 := snapshotFingerprint(snaps2)
	if fp1 == fp2 {
		t.Fatal("fingerprints should differ when timestamp changes")
	}
}

func TestSnapshotFingerprint_DiffersOnKeyChange(t *testing.T) {
	ts := time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC)
	snaps1 := map[string]core.UsageSnapshot{
		"openai": {Timestamp: ts},
	}
	snaps2 := map[string]core.UsageSnapshot{
		"anthropic": {Timestamp: ts},
	}

	fp1 := snapshotFingerprint(snaps1)
	fp2 := snapshotFingerprint(snaps2)
	if fp1 == fp2 {
		t.Fatal("fingerprints should differ when keys change")
	}
}

func TestSnapshotFingerprint_DiffersOnMetricCountChange(t *testing.T) {
	ts := time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC)
	snaps1 := map[string]core.UsageSnapshot{
		"claude_code": {Timestamp: ts, Metrics: map[string]core.Metric{"rpm": {}}},
	}
	snaps2 := map[string]core.UsageSnapshot{
		"claude_code": {Timestamp: ts, Metrics: map[string]core.Metric{"rpm": {}, "tpm": {}}},
	}

	fp1 := snapshotFingerprint(snaps1)
	fp2 := snapshotFingerprint(snaps2)
	if fp1 == fp2 {
		t.Fatal("fingerprints should differ when metric count changes (telemetry enrichment)")
	}
}

func TestViewRuntime_LifecycleAndNilSafety(t *testing.T) {
	// 1. Nil receiver safety
	var nilRuntime *ViewRuntime
	if client := nilRuntime.CurrentClient(); client != nil {
		t.Errorf("nil.CurrentClient() = %v, want nil", client)
	}
	nilRuntime.SetClient(nil)
	if st := nilRuntime.State(); st.Status != DaemonStatusUnknown {
		t.Errorf("nil.State() = %v, want Unknown", st.Status)
	}
	nilRuntime.ResetEnsureThrottle()
	if c := nilRuntime.EnsureClient(context.TODO()); c != nil {
		t.Errorf("nil.EnsureClient() = %v, want nil", c)
	}

	// 2. Normal ViewRuntime lifecycle
	rt := NewViewRuntime(nil, "/tmp/test.sock", false)
	if st := rt.State(); st.Status != DaemonStatusConnecting {
		t.Errorf("initial state = %v, want Connecting", st.Status)
	}

	mockClient := &Client{SocketPath: "/tmp/test.sock"}
	rt.SetClient(mockClient)
	if rt.CurrentClient() != mockClient {
		t.Errorf("CurrentClient() = %v, want %v", rt.CurrentClient(), mockClient)
	}

	rt.ResetEnsureThrottle()
	if rt.CurrentClient() != nil {
		t.Error("ResetEnsureThrottle should clear client")
	}
}

func TestViewRuntime_ReadWithFallback_And_Refresh(t *testing.T) {
	ctx := context.Background()

	// 1. Fallback when client fails or is nil
	rt := NewViewRuntime(nil, "", false)
	frame := rt.Read(ctx)
	if rt.State().Status != DaemonStatusError && rt.State().Status != DaemonStatusConnecting {
		t.Errorf("rt.State().Status = %v", rt.State().Status)
	}
	_ = frame

	// 2. Read with offline client
	offlineClient := NewClient("/tmp/nonexistent_socket_test.sock")
	rt.SetClient(offlineClient)
	frame2 := rt.Read(ctx)
	if rt.State().Status != DaemonStatusError && rt.State().Status != DaemonStatusConnecting {
		t.Errorf("rt.State().Status = %v", rt.State().Status)
	}
	_ = frame2

	// 3. Refresh with offline client returns frame
	frame3 := rt.Refresh(ctx)
	_ = frame3
}

func TestStartBroadcaster_And_WarmUp(t *testing.T) {
	rt := NewViewRuntime(nil, "", false)
	var handledFrames []SnapshotFrame
	handler := func(f SnapshotFrame) {
		handledFrames = append(handledFrames, f)
	}
	stateEmitted := 0
	stateHandler := func(st DaemonState) {
		stateEmitted++
	}

	// 1. WarmUp with canceled context
	ctxCancel, cancel := context.WithCancel(context.Background())
	cancel()

	cancelled := warmUp(ctxCancel, rt, handler, func() { stateEmitted++ })
	if !cancelled {
		t.Error("warmUp with canceled ctx should return true")
	}

	// 2. WarmUp with live mock client
	mockClient := &Client{
		SocketPath: "/tmp/mock.sock",
		http: &http.Client{
			Transport: mockDaemonRoundTripper(func(req *http.Request) (*http.Response, error) {
				used := 10.0
				resp := ReadModelResponse{
					Snapshots: map[string]core.UsageSnapshot{
						"acc1": {
							ProviderID: "prov1",
							AccountID:  "acc1",
							Status:     core.StatusOK,
							Metrics: map[string]core.Metric{
								"cost": {Used: &used, Unit: "USD"},
							},
						},
					},
				}
				body, _ := json.Marshal(resp)
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(body)),
					Header:     make(http.Header),
				}, nil
			}),
		},
	}
	rtMock := NewViewRuntime(nil, "/tmp/mock.sock", false)
	rtMock.SetClient(mockClient)

	cancelledLive := warmUp(context.Background(), rtMock, handler, func() { stateEmitted++ })
	if cancelledLive {
		t.Error("warmUp with live mock client should return false")
	}

	// 3. StartBroadcaster with live mock client
	ctxBroadcast, cancelBroadcast := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancelBroadcast()
	StartBroadcaster(ctxBroadcast, rtMock, 10*time.Millisecond, handler, stateHandler)
	time.Sleep(50 * time.Millisecond)
}

type mockDaemonRoundTripper func(*http.Request) (*http.Response, error)

func (m mockDaemonRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return m(r)
}

func TestFetchReadModel_Success_And_RefreshForWindow(t *testing.T) {
	ctx := context.Background()
	rt := NewViewRuntime(nil, "/tmp/mock.sock", false)

	mockClient := &Client{
		SocketPath: "/tmp/mock.sock",
		http: &http.Client{
			Transport: mockDaemonRoundTripper(func(req *http.Request) (*http.Response, error) {
				if strings.Contains(req.URL.Path, "read-model") {
					resp := ReadModelResponse{
						Snapshots: map[string]core.UsageSnapshot{
							"acc1": {ProviderID: "prov1", AccountID: "acc1", Status: core.StatusOK},
						},
					}
					body, _ := json.Marshal(resp)
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(bytes.NewReader(body)),
						Header:     make(http.Header),
					}, nil
				}
				if strings.Contains(req.URL.Path, "poll") {
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(`{"status":"polled"}`)),
						Header:     make(http.Header),
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{}`)),
					Header:     make(http.Header),
				}, nil
			}),
		},
	}

	rt.SetClient(mockClient)

	// 1. fetchReadModel success
	snaps, err := rt.fetchReadModel(ctx, mockClient, ReadModelRequest{})
	if err != nil {
		t.Fatalf("fetchReadModel error: %v", err)
	}
	if len(snaps) != 1 || snaps["acc1"].AccountID != "acc1" {
		t.Errorf("snapshots = %+v, want acc1", snaps)
	}
	if rt.State().Status != DaemonStatusRunning {
		t.Errorf("state status = %v, want Running", rt.State().Status)
	}

	// 2. Refresh with live client
	frame := rt.Refresh(ctx)
	if len(frame.Snapshots) != 1 {
		t.Errorf("Refresh frame = %+v", frame)
	}
}

func TestEnsureClient_Branches(t *testing.T) {
	// 1. Nil runtime
	var nilRT *ViewRuntime
	if client := nilRT.EnsureClient(context.Background()); client != nil {
		t.Error("nilRT.EnsureClient should return nil")
	}

	// 2. Empty socket path
	rtEmpty := NewViewRuntime(nil, "", false)
	if client := rtEmpty.EnsureClient(context.Background()); client != nil {
		t.Error("rtEmpty.EnsureClient should return nil")
	}
	if rtEmpty.State().Status != DaemonStatusError {
		t.Errorf("rtEmpty status = %v, want DaemonStatusError", rtEmpty.State().Status)
	}

	// 3. ResetEnsureThrottle
	rt := NewViewRuntime(nil, "/tmp/test.sock", false)
	rt.ResetEnsureThrottle()
}

func TestViewRuntime_ReadForWindow_And_Wrappers(t *testing.T) {
	mockClient := &Client{
		SocketPath: "/tmp/mock.sock",
		http: &http.Client{
			Transport: mockDaemonRoundTripper(func(req *http.Request) (*http.Response, error) {
				resp := ReadModelResponse{
					Snapshots: map[string]core.UsageSnapshot{
						"acc1": {ProviderID: "prov1", AccountID: "acc1", Status: core.StatusOK},
					},
				}
				body, _ := json.Marshal(resp)
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(body)),
					Header:     make(http.Header),
				}, nil
			}),
		},
	}

	rt := NewViewRuntime(nil, "/tmp/mock.sock", false)
	rt.SetClient(mockClient)
	ctx := context.Background()

	frame1 := rt.Read(ctx)
	if len(frame1.Snapshots) != 1 || frame1.Snapshots["acc1"].AccountID != "acc1" {
		t.Fatalf("Read failed: %+v", frame1)
	}
}

func TestViewRuntime_ColdStartLoadingState(t *testing.T) {
	origSpawn := spawnDaemonFunc
	spawnDaemonFunc = func(socketPath string, verbose bool) error {
		return fmt.Errorf("spawn disabled in test")
	}
	defer func() { spawnDaemonFunc = origSpawn }()

	rt := NewViewRuntime(nil, "/tmp/nonexistent_test_12345.sock", false)
	if st := rt.State(); st.Status != DaemonStatusConnecting {
		t.Fatalf("initial cold start state = %v, want Connecting", st.Status)
	}

	frame := rt.Read(context.Background())
	if len(frame.Snapshots) != 0 {
		t.Fatalf("cold start snapshots = %v, want empty", frame.Snapshots)
	}
	if st := rt.State(); st.Status != DaemonStatusError && st.Status != DaemonStatusConnecting {
		t.Fatalf("cold start failed state = %v, want Error or Connecting", st.Status)
	}
}

func TestViewRuntime_DisconnectReturnsLastGoodSnapshots(t *testing.T) {
	origSpawn := spawnDaemonFunc
	spawnDaemonFunc = func(socketPath string, verbose bool) error {
		return fmt.Errorf("spawn disabled in test")
	}
	defer func() { spawnDaemonFunc = origSpawn }()

	isOnline := true
	mockClient := &Client{
		SocketPath: "/tmp/mock.sock",
		http: &http.Client{
			Transport: mockDaemonRoundTripper(func(req *http.Request) (*http.Response, error) {
				if !isOnline {
					return nil, fmt.Errorf("connection refused")
				}
				resp := ReadModelResponse{
					Snapshots: map[string]core.UsageSnapshot{
						"acc1": {
							ProviderID: "prov1",
							AccountID:  "acc1",
							Status:     core.StatusOK,
							Metrics: map[string]core.Metric{
								"requests": {Used: ptr(42.0)},
							},
						},
					},
				}
				body, _ := json.Marshal(resp)
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(body)),
					Header:     make(http.Header),
				}, nil
			}),
		},
	}

	rt := NewViewRuntime(nil, "/tmp/mock.sock", false)
	rt.SetClient(mockClient)
	ctx := context.Background()

	// 1. Initial successful read
	frame := rt.Read(ctx)
	if len(frame.Snapshots) != 1 {
		t.Fatalf("initial read failed: %+v", frame)
	}
	if rt.State().Status != DaemonStatusRunning {
		t.Fatalf("state = %v, want Running", rt.State().Status)
	}

	// 2. Disconnect daemon
	isOnline = false

	// 3. Read again on disconnect -> returns last good snapshots
	frameAfterDisconnect := rt.Read(ctx)
	if len(frameAfterDisconnect.Snapshots) != 1 {
		t.Fatalf("expected last-good snapshots on disconnect, got: %+v", frameAfterDisconnect)
	}
	if snap, ok := frameAfterDisconnect.Snapshots["acc1"]; !ok || snap.Metrics["requests"].Used == nil || *snap.Metrics["requests"].Used != 42.0 {
		t.Fatalf("expected cached snapshot with metric=42, got: %+v", frameAfterDisconnect.Snapshots)
	}
	if rt.State().Status != DaemonStatusError {
		t.Fatalf("state on disconnect = %v, want Error", rt.State().Status)
	}
}

func TestOverlappingClientRefreshes_DoNotMultiplyUpstreamFetches(t *testing.T) {
	var upstreamFetches sync.WaitGroup
	var fakeUpstreamFetchCount int
	var fetchMu sync.Mutex

	scheduler := newPollScheduler(30 * time.Second)

	transport := mockDaemonRoundTripper(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/v1/poll" {
			genID, isLeader, done := scheduler.BeginGeneration()
			if isLeader {
				fetchMu.Lock()
				fakeUpstreamFetchCount++
				fetchMu.Unlock()
				// Simulate upstream fetch work duration so concurrent calls overlap
				time.Sleep(50 * time.Millisecond)
				scheduler.EndGeneration(genID)
			} else {
				// Follower waits for generation completion without making upstream calls
				<-done
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"status":"polled"}`)),
				Header:     make(http.Header),
			}, nil
		}
		if req.URL.Path == "/v1/read-model" {
			resp := ReadModelResponse{
				Snapshots: map[string]core.UsageSnapshot{
					"shared-account": {
						ProviderID: "shared-provider",
						AccountID:  "shared-account",
						Status:     core.StatusOK,
					},
				},
			}
			body, _ := json.Marshal(resp)
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader(body)),
				Header:     make(http.Header),
			}, nil
		}
		return &http.Response{StatusCode: http.StatusNotFound}, nil
	})

	// Create 3 distinct client runtimes representing:
	// 1. TUI dashboard ViewRuntime
	// 2. Web server collector ViewRuntime
	// 3. CLI get command client
	client1 := NewMockClient("/tmp/mock.sock", transport)
	rt1 := NewViewRuntime(nil, "/tmp/mock.sock", false)
	rt1.SetClient(client1)

	client2 := NewMockClient("/tmp/mock.sock", transport)
	rt2 := NewViewRuntime(nil, "/tmp/mock.sock", false)
	rt2.SetClient(client2)

	client3 := NewMockClient("/tmp/mock.sock", transport)
	rt3 := NewViewRuntime(nil, "/tmp/mock.sock", false)
	rt3.SetClient(client3)

	const numClients = 3
	upstreamFetches.Add(numClients)
	frames := make([]SnapshotFrame, numClients)

	// Launch all 3 client refreshes simultaneously
	startBarrier := make(chan struct{})
	rts := []*ViewRuntime{rt1, rt2, rt3}

	for i := 0; i < numClients; i++ {
		go func(idx int) {
			defer upstreamFetches.Done()
			<-startBarrier
			frames[idx] = rts[idx].Refresh(context.Background())
		}(i)
	}

	close(startBarrier)
	upstreamFetches.Wait()

	// All 3 presentations must receive the refreshed snapshot
	for i, frame := range frames {
		if len(frame.Snapshots) != 1 || frame.Snapshots["shared-account"].AccountID != "shared-account" {
			t.Fatalf("client %d received invalid frame: %+v", i, frame)
		}
	}

	// But fake upstream fetches must have executed EXACTLY ONCE for this overlapping generation
	fetchMu.Lock()
	count := fakeUpstreamFetchCount
	fetchMu.Unlock()

	if count != 1 {
		t.Fatalf("expected exactly 1 fake upstream fetch across %d overlapping client refreshes, got %d", numClients, count)
	}
}
