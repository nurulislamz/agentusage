package daemon

import (
	"cmp"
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

const APIVersion = "v1"

var errDaemonUnavailable = errors.New("daemon unavailable")

type ReadModelResponse struct {
	Snapshots map[string]core.UsageSnapshot `json:"snapshots"`
}

type HealthResponse struct {
	Status           string `json:"status"`
	DaemonVersion    string `json:"daemon_version,omitempty"`
	APIVersion       string `json:"api_version,omitempty"`
	ProviderRegistry string `json:"provider_registry_hash,omitempty"`
}

// Client talks to the daemon over its unix socket.
type Client struct {
	SocketPath string
	http       *http.Client
}

func NewClient(socketPath string) *Client {
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	return NewClientWithTransport(socketPath, &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
		DisableCompression: true,
		DisableKeepAlives:  true,
	})
}

// NewClientWithTransport lets tests answer requests without a socket.
func NewClientWithTransport(socketPath string, rt http.RoundTripper) *Client {
	return &Client{SocketPath: socketPath, http: &http.Client{Transport: rt}}
}

// call sends one request and decodes a JSON reply into out. A timeout of 0
// waits as long as ctx allows.
func (c *Client) call(ctx context.Context, timeout time.Duration, method, path string, out any) error {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://unix"+path, nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("daemon %s: reading response: %w", req.URL.Path, err)
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("daemon %s: HTTP %d: %s", req.URL.Path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("daemon %s: decoding response: %w", req.URL.Path, err)
	}
	return nil
}

func (c *Client) HealthInfo(ctx context.Context) (out HealthResponse, err error) {
	err = c.call(ctx, 12*time.Second, http.MethodGet, "/healthz", &out)
	return out, err
}

// ReadModel returns the latest snapshot of every account shown on the dashboard.
func (c *Client) ReadModel(ctx context.Context) (map[string]core.UsageSnapshot, error) {
	var out ReadModelResponse
	err := c.call(ctx, 12*time.Second, http.MethodPost, "/v1/read-model", &out)
	return out.Snapshots, err
}

// RequestPollWait kicks a provider poll (one account, or all when accountID
// is empty) and blocks until it finishes; force bypasses rate-limit backoff.
func (c *Client) RequestPollWait(ctx context.Context, accountID string, force bool) error {
	q := url.Values{}
	if force {
		q.Set("force", "1")
	}
	if accountID != "" {
		q.Set("account_id", accountID)
	}
	path := "/v1/poll"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	return c.call(ctx, 0, http.MethodPost, path, &struct{}{})
}

type SnapshotFrame struct {
	Snapshots map[string]core.UsageSnapshot
}

type DaemonStatus string

const (
	DaemonConnecting DaemonStatus = "connecting" // attempting to reach the daemon
	DaemonRunning    DaemonStatus = "running"    // healthy and current
	DaemonOutdated   DaemonStatus = "outdated"   // healthy but wrong version
	DaemonError      DaemonStatus = "error"
)

type DaemonState struct {
	Status  DaemonStatus
	Message string
}

// ViewRuntime keeps a UI connected to the daemon: it starts the daemon when
// needed and falls back to the last good snapshots while it is away.
type ViewRuntime struct {
	socketPath string
	verbose    bool

	ensureMu    sync.Mutex // one daemon start at a time
	lastEnsured time.Time

	mu       sync.Mutex // guards the fields below
	client   *Client
	state    DaemonState
	lastGood map[string]core.UsageSnapshot
}

func NewViewRuntime(socketPath string, verbose bool) *ViewRuntime {
	return &ViewRuntime{socketPath: strings.TrimSpace(socketPath), verbose: verbose, state: DaemonState{Status: DaemonConnecting}}
}

func (r *ViewRuntime) currentClient() *Client {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.client
}

func (r *ViewRuntime) SetClient(client *Client) {
	r.mu.Lock()
	r.client = client
	r.mu.Unlock()
}

func (r *ViewRuntime) State() DaemonState {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state
}

func (r *ViewRuntime) setState(err error) {
	r.mu.Lock()
	r.state = classifyError(err)
	r.mu.Unlock()
}

// ensureClient returns the current client, starting the daemon if there is
// none. It returns nil when that fails or was tried a moment ago.
func (r *ViewRuntime) ensureClient(ctx context.Context) *Client {
	r.ensureMu.Lock()
	defer r.ensureMu.Unlock()
	if client := r.currentClient(); client != nil || time.Since(r.lastEnsured) < 1200*time.Millisecond {
		return client
	}
	r.lastEnsured = time.Now()
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	client, err := EnsureRunning(ctx, r.socketPath, r.verbose)
	r.setState(err)
	r.SetClient(client)
	return client
}

// Refresh polls one account (or all when accountID is empty), then reads.
func (r *ViewRuntime) Refresh(ctx context.Context, accountID string) SnapshotFrame {
	if client := r.ensureClient(ctx); client != nil {
		if err := client.RequestPollWait(ctx, accountID, true); err != nil {
			log.Printf("daemon poll error: %v", err)
		}
	}
	return r.Read(ctx)
}

// Read returns the latest snapshots, or the last good ones when the daemon is
// unreachable or has nothing usable.
func (r *ViewRuntime) Read(ctx context.Context) SnapshotFrame {
	snaps, err := r.readModel(ctx)
	if err != nil {
		log.Printf("daemon read-model error: %v", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if SnapshotsHaveUsableData(snaps) {
		r.lastGood = snaps
	} else if len(r.lastGood) > 0 {
		snaps = r.lastGood
	}
	return SnapshotFrame{Snapshots: core.DeepCloneSnapshots(snaps)}
}

// readModel reads once, and once more after reconnecting.
func (r *ViewRuntime) readModel(ctx context.Context) (snaps map[string]core.UsageSnapshot, err error) {
	for range 2 {
		client := r.ensureClient(ctx)
		if client == nil {
			return nil, cmp.Or(err, errDaemonUnavailable)
		}
		readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		snaps, err = client.ReadModel(readCtx)
		cancel()
		r.setState(err)
		if err == nil {
			return snaps, nil
		}
		r.SetClient(nil)
	}
	return nil, err
}

// StartBroadcaster reads in the background and hands over changed snapshots
// and the daemon state. It reads every second for the first few tries, until
// there is usable data.
func StartBroadcaster(ctx context.Context, rt *ViewRuntime, refreshInterval time.Duration, onFrame func(SnapshotFrame), onState func(DaemonState)) {
	interval := max(time.Second, min(5*time.Second, refreshInterval/3))
	go func() {
		onState(rt.State())
		last, ready := "", false
		for attempt := 0; ctx.Err() == nil; attempt++ {
			frame := rt.Read(ctx)
			onState(rt.State())
			if fp := snapshotFingerprint(frame.Snapshots); fp != last && fp != "" {
				last = fp
				onFrame(frame)
			}
			ready = ready || attempt >= 8 || SnapshotsHaveUsableData(frame.Snapshots)
			wait := interval
			if !ready {
				wait = time.Second
			}
			select {
			case <-ctx.Done():
			case <-time.After(wait):
			}
		}
	}()
}

// snapshotFingerprint changes when an account's status, timestamp or number of
// metrics changes, so unchanged frames can be skipped.
func snapshotFingerprint(snaps map[string]core.UsageSnapshot) string {
	var b strings.Builder
	for _, id := range slices.Sorted(maps.Keys(snaps)) {
		snap := snaps[id]
		fmt.Fprintf(&b, "%s:%s:%d:%d:%d,", id, snap.Status, snap.Timestamp.UnixNano(), len(snap.Metrics), len(snap.Resets))
	}
	return b.String()
}
