package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers"
	"github.com/nurulislamz/agentusage/internal/version"
)

type Config struct {
	SnapshotsPath string
	SocketPath    string
	PollInterval  time.Duration
	Verbose       bool
}

type Service struct {
	cfg          Config
	ctx          context.Context
	now          func() time.Time
	providerByID map[string]core.UsageProvider

	mu       sync.Mutex // guards the fields below
	accounts map[string]accountState
	polling  chan struct{} // closed when the running poll ends, nil when idle
}

// RunServer runs the daemon until it is interrupted.
func RunServer(cfg Config) error {
	log.SetOutput(io.Discard)
	if cfg.Verbose {
		log.SetOutput(os.Stderr)
	}
	LoadServiceEnv()
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	stopped, err := startService(ctx, cfg)
	if err != nil {
		return err
	}
	<-stopped
	return nil
}

func newService(ctx context.Context, cfg Config) *Service {
	s := &Service{cfg: cfg, ctx: ctx, now: time.Now, providerByID: map[string]core.UsageProvider{}, accounts: map[string]accountState{}}
	for _, provider := range providers.AllProviders() {
		s.providerByID[provider.ID()] = provider
	}
	loaded, err := LoadSnapshots(cfg.SnapshotsPath)
	if err != nil {
		log.Printf("[daemon] warning: failed to load snapshots: %v", err)
	}
	for id, snap := range loaded {
		s.accounts[id] = accountState{snap: &snap, fetchedAt: snap.Timestamp}
	}
	return s
}

// startService serves the socket and polls until ctx ends. The returned
// channel closes once the socket is gone.
func startService(ctx context.Context, cfg Config) (<-chan struct{}, error) {
	s := newService(ctx, cfg)
	stopped, err := s.serveSocket(ctx)
	if err != nil {
		return nil, err
	}
	logf("daemon_start", "socket=%s snapshots=%s loaded=%d poll_interval=%s", cfg.SocketPath, cfg.SnapshotsPath, len(s.accounts), cfg.PollInterval)
	go s.runPollLoop(ctx)
	return stopped, nil
}

func (s *Service) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, HealthResponse{Status: "ok", DaemonVersion: strings.TrimSpace(version.Version), APIVersion: APIVersion, ProviderRegistry: ProviderRegistryHash()})
	})
	mux.HandleFunc("POST /v1/poll", func(w http.ResponseWriter, r *http.Request) {
		// The daemon's context, so a poll outlives a client that hangs up.
		s.poll(s.ctx, strings.TrimSpace(r.URL.Query().Get("account_id")), true, r.URL.Query().Get("force") == "1")
		writeJSON(w, map[string]string{"status": "polled"})
	})
	mux.HandleFunc("POST /v1/read-model", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, ReadModelResponse{Snapshots: s.readModel()})
	})
	return mux
}

func (s *Service) serveSocket(ctx context.Context) (<-chan struct{}, error) {
	path := s.cfg.SocketPath
	if err := EnsureSocketPathAvailable(path); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create daemon socket dir: %w", err)
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen daemon socket: %w", err)
	}
	_ = os.Chmod(path, 0o600)

	server := &http.Server{
		Handler:           s.handler(),
		ReadHeaderTimeout: 2 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       20 * time.Second,
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
		_ = os.Remove(path)
	}()
	go func() {
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			logf("socket_server_error", "error=%v", err)
		}
	}()
	return stopped, nil
}

// EnsureSocketPathAvailable removes a stale socket and fails when a daemon is
// already listening or the path is some other file.
func EnsureSocketPathAvailable(path string) error {
	if path == "" {
		return errors.New("daemon socket path is empty")
	}
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat socket path %s: %w", path, err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("socket path %s already exists and is not a socket", path)
	}
	if conn, err := net.DialTimeout("unix", path, 450*time.Millisecond); err == nil {
		_ = conn.Close()
		return errors.New(strings.TrimSpace(fmt.Sprintf("daemon already running on socket %s\n%s", path, SocketOwnerSummary(path))))
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove stale daemon socket %s: %w", path, err)
	}
	return nil
}

// readModel returns every dashboard account with its latest snapshot, or an
// UNKNOWN one before the first poll.
func (s *Service) readModel() map[string]core.UsageSnapshot {
	out := map[string]core.UsageSnapshot{}
	accounts, err := loadAccountsFunc()
	if err != nil {
		logf("read_model_config_warning", "error=%v", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, acct := range accounts {
		snap := core.NewUsageSnapshot(acct.Provider, acct.ID)
		snap.Status = core.StatusUnknown
		if state := s.accounts[acct.ID]; state.snap != nil {
			snap = state.snap.DeepClone()
		}
		out[acct.ID] = snap
	}
	return out
}

func writeJSON(w http.ResponseWriter, payload any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(payload)
}

// logf writes one event line; RunServer discards them unless verbose.
func logf(event, format string, args ...any) {
	log.Printf("daemon event=%s %s", event, fmt.Sprintf(format, args...))
}

// ProviderRegistryHash returns a stable fingerprint for the set of registered providers.
func ProviderRegistryHash() string {
	var ids []string
	for _, provider := range providers.AllProviders() {
		ids = append(ids, provider.ID())
	}
	slices.Sort(ids)
	sum := sha256.Sum256([]byte(strings.Join(ids, ",")))
	return hex.EncodeToString(sum[:])
}

type snapshotFile struct {
	Version   int                           `json:"version"`
	UpdatedAt time.Time                     `json:"updated_at"`
	Snapshots map[string]core.UsageSnapshot `json:"snapshots"`
}

// LoadSnapshots reads the latest snapshot per account. A missing file is empty.
func LoadSnapshots(path string) (map[string]core.UsageSnapshot, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var file snapshotFile
	if err == nil {
		err = json.Unmarshal(data, &file)
	}
	if err != nil {
		return nil, fmt.Errorf("read snapshots file %s: %w", path, err)
	}
	return file.Snapshots, nil
}

// persistSnapshots atomically writes all snapshots to disk with mode 0600.
func (s *Service) persistSnapshots() error {
	file := snapshotFile{Version: 1, UpdatedAt: s.now().UTC(), Snapshots: map[string]core.UsageSnapshot{}}
	s.mu.Lock()
	for id, state := range s.accounts {
		if state.snap != nil {
			file.Snapshots[id] = *state.snap // never modified once stored
		}
	}
	s.mu.Unlock()
	payload, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal snapshots file: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(s.cfg.SnapshotsPath), 0o700); err != nil {
		return fmt.Errorf("create snapshots dir: %w", err)
	}
	if err := core.WriteFileAtomic(s.cfg.SnapshotsPath, append(payload, '\n')); err != nil {
		return fmt.Errorf("write snapshots file: %w", err)
	}
	return nil
}
