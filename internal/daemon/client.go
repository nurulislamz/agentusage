package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

type Client struct {
	SocketPath string
	http       *http.Client
}

func NewClient(socketPath string) *Client {
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
		DisableCompression: true,
		DisableKeepAlives:  true,
	}
	return &Client{
		SocketPath: socketPath,
		http: &http.Client{
			Transport: transport,
			Timeout:   12 * time.Second,
		},
	}
}

func (c *Client) HealthInfo(ctx context.Context) (HealthResponse, error) {
	if c == nil || strings.TrimSpace(c.SocketPath) == "" {
		return HealthResponse{}, fmt.Errorf("daemon client is not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/healthz", nil)
	if err != nil {
		return HealthResponse{}, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return HealthResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return HealthResponse{}, fmt.Errorf("daemon health status: %s", resp.Status)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return HealthResponse{}, fmt.Errorf("daemon: reading health response body: %w", err)
	}
	if len(body) == 0 {
		return HealthResponse{Status: "ok"}, nil
	}
	var out HealthResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return HealthResponse{}, fmt.Errorf("decode daemon health response: %w", err)
	}
	if strings.TrimSpace(out.Status) == "" {
		out.Status = "ok"
	}
	return out, nil
}

func (c *Client) ReadModel(
	ctx context.Context,
	request ReadModelRequest,
) (map[string]core.UsageSnapshot, error) {
	payload, err := json.Marshal(request)
	if err != nil {
		return nil, fmt.Errorf("marshal daemon read-model request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		"http://unix/v1/read-model",
		bytes.NewReader(payload),
	)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("daemon read-model failed: %s", strings.TrimSpace(string(body)))
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("daemon: reading read-model response body: %w", err)
	}

	var out ReadModelResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode daemon read-model response: %w", err)
	}
	if out.Snapshots == nil {
		out.Snapshots = map[string]core.UsageSnapshot{}
	}
	return out.Snapshots, nil
}

// RequestPollWait kicks a provider poll (one account, or all when accountID
// is empty) and blocks until it finishes; force bypasses rate-limit backoff.
func (c *Client) RequestPollWait(ctx context.Context, accountID string, force bool) error {
	if c == nil || strings.TrimSpace(c.SocketPath) == "" {
		return fmt.Errorf("daemon client is not configured")
	}
	q := url.Values{"wait": {"1"}}
	if force {
		q.Set("force", "1")
	}
	if accountID != "" {
		q.Set("account_id", accountID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/v1/poll?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	httpClient := c.http
	if c.http != nil {
		cloned := *c.http
		cloned.Timeout = 0
		httpClient = &cloned
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("daemon poll kick failed: %s", strings.TrimSpace(string(body)))
	}
	return nil
}

type ViewRuntime struct {
	clientMu sync.RWMutex
	client   *Client

	socketPath string
	verbose    bool

	ensureMu          sync.Mutex
	lastEnsureAttempt time.Time

	logThrottle *core.LogThrottle

	stateMu sync.RWMutex
	state   DaemonState

	lastGoodMu        sync.RWMutex
	lastGoodSnapshots map[string]core.UsageSnapshot
}

func NewViewRuntime(
	client *Client,
	socketPath string,
	verbose bool,
) *ViewRuntime {
	return &ViewRuntime{
		client:      client,
		socketPath:  strings.TrimSpace(socketPath),
		verbose:     verbose,
		logThrottle: core.NewLogThrottle(8, time.Minute),
		state:       DaemonState{Status: DaemonStatusConnecting},
	}
}

func (r *ViewRuntime) CurrentClient() *Client {
	if r == nil {
		return nil
	}
	r.clientMu.RLock()
	defer r.clientMu.RUnlock()
	return r.client
}

func (r *ViewRuntime) SetClient(client *Client) {
	if r == nil {
		return
	}
	r.clientMu.Lock()
	r.client = client
	r.clientMu.Unlock()
}

func (r *ViewRuntime) EnsureClient(ctx context.Context) *Client {
	if r == nil {
		return nil
	}
	if client := r.CurrentClient(); client != nil {
		return client
	}
	if strings.TrimSpace(r.socketPath) == "" {
		r.setState(DaemonState{Status: DaemonStatusError, Message: "Socket path not configured"})
		return nil
	}

	r.ensureMu.Lock()
	defer r.ensureMu.Unlock()

	if client := r.CurrentClient(); client != nil {
		return client
	}
	if !r.lastEnsureAttempt.IsZero() && time.Since(r.lastEnsureAttempt) < 1200*time.Millisecond {
		return nil
	}
	r.lastEnsureAttempt = time.Now()

	ensureCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()

	client, err := EnsureRunning(ensureCtx, r.socketPath, r.verbose)
	if err != nil {
		r.setState(ClassifyEnsureError(err))
		return nil
	}
	r.setState(DaemonState{Status: DaemonStatusRunning})
	r.SetClient(client)
	return client
}

func (r *ViewRuntime) setState(state DaemonState) {
	if r == nil {
		return
	}
	r.stateMu.Lock()
	r.state = state
	r.stateMu.Unlock()
}

func (r *ViewRuntime) State() DaemonState {
	if r == nil {
		return DaemonState{Status: DaemonStatusUnknown}
	}
	r.stateMu.RLock()
	defer r.stateMu.RUnlock()
	return r.state
}

// NewMockClient creates a Client with a custom RoundTripper for tests.
func NewMockClient(socketPath string, rt http.RoundTripper) *Client {
	return &Client{
		SocketPath: socketPath,
		http: &http.Client{
			Transport: rt,
			Timeout:   12 * time.Second,
		},
	}
}

func (r *ViewRuntime) Read(ctx context.Context) SnapshotFrame {
	return r.readFrame(ctx, false)
}

// Refresh kicks a blocking daemon poll, then reads the latest snapshots.
func (r *ViewRuntime) Refresh(ctx context.Context) SnapshotFrame {
	return r.RefreshAccount(ctx, "")
}

// RefreshAccount kicks a blocking daemon poll for a specific account (or all accounts if empty),
// then reads the latest snapshots.
func (r *ViewRuntime) RefreshAccount(ctx context.Context, accountID string) SnapshotFrame {
	var frame SnapshotFrame
	if r == nil {
		return frame
	}
	client := r.CurrentClient()
	if client == nil {
		client = r.EnsureClient(ctx)
	}
	if client != nil {
		if err := client.RequestPollWait(ctx, accountID, true); err != nil {
			r.throttledLogError(err)
		}
	}
	return r.readFrame(ctx, true)
}

func (r *ViewRuntime) readFrame(ctx context.Context, refresh bool) SnapshotFrame {
	var frame SnapshotFrame
	if r == nil {
		return frame
	}

	client := r.CurrentClient()
	if client == nil {
		client = r.EnsureClient(ctx)
	}

	snaps, err := r.fetchReadModel(ctx, client, ReadModelRequest{Refresh: refresh})
	if err != nil {
		r.throttledLogError(err)
		r.lastGoodMu.RLock()
		if len(r.lastGoodSnapshots) > 0 {
			frame.Snapshots = core.DeepCloneSnapshots(r.lastGoodSnapshots)
		}
		r.lastGoodMu.RUnlock()
		return frame
	}
	if len(snaps) > 0 && SnapshotsHaveUsableData(snaps) {
		r.lastGoodMu.Lock()
		r.lastGoodSnapshots = core.DeepCloneSnapshots(snaps)
		r.lastGoodMu.Unlock()
		frame.Snapshots = snaps
		return frame
	}
	r.lastGoodMu.RLock()
	if len(r.lastGoodSnapshots) > 0 {
		frame.Snapshots = core.DeepCloneSnapshots(r.lastGoodSnapshots)
		r.lastGoodMu.RUnlock()
		return frame
	}
	r.lastGoodMu.RUnlock()
	frame.Snapshots = snaps
	return frame
}

func (r *ViewRuntime) fetchReadModel(
	ctx context.Context,
	client *Client,
	request ReadModelRequest,
) (map[string]core.UsageSnapshot, error) {
	if client == nil {
		return nil, errDaemonUnavailable
	}

	readTimeout := 5 * time.Second
	if request.Refresh {
		readTimeout = 15 * time.Second
	}
	readCtx, cancel := context.WithTimeout(ctx, readTimeout)
	snaps, err := client.ReadModel(readCtx, request)
	cancel()

	if err == nil {
		r.setState(DaemonState{Status: DaemonStatusRunning})
		return snaps, nil
	}

	r.SetClient(nil)
	recovered := r.EnsureClient(ctx)
	if recovered == nil {
		return nil, err
	}

	retryCtx, retryCancel := context.WithTimeout(ctx, readTimeout)
	snaps, err = recovered.ReadModel(retryCtx, request)
	retryCancel()
	if err == nil {
		r.setState(DaemonState{Status: DaemonStatusRunning})
	} else {
		r.setState(ClassifyEnsureError(err))
	}
	return snaps, err
}

func (r *ViewRuntime) throttledLogError(err error) {
	if r != nil && r.logThrottle.Allow("read_model_error", 2*time.Second, time.Now()) {
		log.Printf("daemon read-model error: %v", err)
	}
}

func StartBroadcaster(
	ctx context.Context,
	rt *ViewRuntime,
	refreshInterval time.Duration,
	handler SnapshotHandler,
	stateHandler StateHandler,
) {
	interval := refreshInterval / 3
	if interval <= 0 {
		interval = 4 * time.Second
	}
	interval = max(1*time.Second, min(5*time.Second, interval))

	emitState := func() {
		if stateHandler != nil {
			stateHandler(rt.State())
		}
	}

	go func() {
		emitState()
		if warmUp(ctx, rt, handler, emitState) {
			return
		}

		var lastFingerprint string
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				frame := rt.Read(ctx)
				emitState()
				if len(frame.Snapshots) == 0 {
					continue
				}
				fp := snapshotFingerprint(frame.Snapshots)
				if fp == lastFingerprint {
					continue
				}
				lastFingerprint = fp
				handler(frame)
			}
		}
	}()
}

// snapshotFingerprint builds a lightweight fingerprint from snapshot keys,
// status, timestamps, and metric/reset counts so the broadcaster can skip
// sending unchanged frames.
func snapshotFingerprint(snaps map[string]core.UsageSnapshot) string {
	if len(snaps) == 0 {
		return ""
	}
	keys := slices.Sorted(maps.Keys(snaps))
	var b strings.Builder
	for _, k := range keys {
		snap := snaps[k]
		b.WriteString(k)
		b.WriteByte(':')
		b.WriteString(string(snap.Status))
		b.WriteByte(':')
		b.WriteString(snap.Timestamp.UTC().Format(time.RFC3339Nano))
		fmt.Fprintf(&b, ":%d:%d", len(snap.Metrics), len(snap.Resets))
		b.WriteByte(',')
	}
	return b.String()
}

func warmUp(ctx context.Context, rt *ViewRuntime, handler SnapshotHandler, emitState func()) (cancelled bool) {
	frame := rt.Read(ctx)
	emitState()
	if len(frame.Snapshots) > 0 {
		handler(frame)
		if SnapshotsHaveUsableData(frame.Snapshots) {
			return false
		}
	}

	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	for attempts := 0; attempts < 8; attempts++ {
		select {
		case <-ctx.Done():
			return true
		case <-ticker.C:
			frame := rt.Read(ctx)
			emitState()
			if len(frame.Snapshots) == 0 {
				continue
			}
			handler(frame)
			if SnapshotsHaveUsableData(frame.Snapshots) {
				return false
			}
		}
	}
	return false
}

const APIVersion = "v1"

var errDaemonUnavailable = errors.New("daemon unavailable")

type Config struct {
	SnapshotsPath string
	SocketPath    string
	PollInterval  time.Duration
	Verbose       bool
}

type ReadModelAccount struct {
	AccountID  string `json:"account_id"`
	ProviderID string `json:"provider_id"`
}

type ReadModelRequest struct {
	Accounts []ReadModelAccount `json:"accounts,omitempty"`
	Refresh  bool               `json:"refresh,omitempty"`
}

type ReadModelResponse struct {
	Snapshots map[string]core.UsageSnapshot `json:"snapshots"`
}

type HealthResponse struct {
	Status           string `json:"status"`
	DaemonVersion    string `json:"daemon_version,omitempty"`
	APIVersion       string `json:"api_version,omitempty"`
	ProviderRegistry string `json:"provider_registry_hash,omitempty"`
}

// providerPollState tracks per-account latest snapshot and change detection state.
type providerPollState struct {
	lastFetchAt time.Time
	lastSnap    core.UsageSnapshot
	hasSnap     bool
}

type SnapshotFrame struct {
	Snapshots map[string]core.UsageSnapshot
}

type SnapshotHandler func(SnapshotFrame)

type DaemonStatus int

const (
	DaemonStatusUnknown      DaemonStatus = iota
	DaemonStatusConnecting                // attempting to reach daemon
	DaemonStatusNotInstalled              // service not installed
	DaemonStatusStarting                  // service installed, waiting for health
	DaemonStatusRunning                   // healthy and current
	DaemonStatusOutdated                  // healthy but wrong version
	DaemonStatusError                     // unrecoverable error
)

type DaemonState struct {
	Status      DaemonStatus
	Message     string
	InstallHint string
}

type StateHandler func(DaemonState)
