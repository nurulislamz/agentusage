package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/observability"
	"github.com/nurulislamz/agentusage/internal/providers"
)

type Service struct {
	cfg Config
	ctx context.Context

	snapshotStore *SnapshotStore
	providerByID  map[string]core.UsageProvider
	logThrottle   *core.LogThrottle
	pollScheduler *PollScheduler

	pollStateMu sync.Mutex
	pollState   map[string]*providerPollState // latest snapshot + change detection per account
	pollMu      sync.Mutex                    // serializes pollProviders (ticker vs wait=1)

	// pollKick coalesces on-demand poll requests.
	pollKick chan struct{}

	// clock provides the wall-clock used for snapshot timestamps and tests.
	clock core.Clock
}

// RequestPoll asks the poll loop to run provider Fetch() as soon as possible.
// Safe to call from any goroutine; no-ops when the service is nil.
func (s *Service) RequestPoll() {
	if s == nil || s.pollKick == nil {
		return
	}
	select {
	case s.pollKick <- struct{}{}:
	default:
	}
}

func (s *Service) now() time.Time {
	if s.clock != nil {
		return s.clock.Now()
	}
	return time.Now()
}

func RunServer(cfg Config) error {
	if !cfg.Verbose {
		log.SetOutput(io.Discard)
	}

	LoadServiceEnv()

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	svc, err := startService(ctx, cfg)
	if err != nil {
		return err
	}
	defer svc.Close()

	<-ctx.Done()
	svc.infof("daemon_stop", "reason=signal")
	_ = observability.Flush(context.Background())
	return nil
}

func startService(ctx context.Context, cfg Config) (*Service, error) {
	if strings.TrimSpace(cfg.SnapshotsPath) == "" {
		defaultSnapshotsPath, err := config.DefaultSnapshotsPath()
		if err != nil {
			return nil, err
		}
		cfg.SnapshotsPath = defaultSnapshotsPath
	}
	if strings.TrimSpace(cfg.SocketPath) == "" {
		defaultSocketPath, err := config.DefaultSocketPath()
		if err != nil {
			return nil, err
		}
		cfg.SocketPath = defaultSocketPath
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 30 * time.Second
	}

	snapStore := NewSnapshotStore(cfg.SnapshotsPath)
	pollState := make(map[string]*providerPollState)
	if loaded, err := snapStore.Load(); err != nil {
		log.Printf("[daemon] warning: failed to load snapshots from %s: %v", cfg.SnapshotsPath, err)
	} else {
		for id, snap := range loaded {
			pollState[id] = &providerPollState{
				lastFetchAt: snap.Timestamp,
				lastSnap:    snap,
				hasSnap:     true,
			}
		}
	}

	svc := &Service{
		cfg:           cfg,
		ctx:           ctx,
		snapshotStore: snapStore,
		providerByID:  providersByID(),
		logThrottle:   core.NewLogThrottle(200, 10*time.Minute),
		pollScheduler: newPollScheduler(cfg.PollInterval),
		pollState:     pollState,
		pollKick:      make(chan struct{}, 1),
		clock:         core.SystemClock{},
	}

	svc.infof(
		"daemon_start",
		"socket=%s snapshots=%s loaded=%d poll_interval=%s providers=%d",
		svc.cfg.SocketPath,
		svc.cfg.SnapshotsPath,
		len(pollState),
		svc.cfg.PollInterval,
		len(svc.providerByID),
	)

	if err := svc.startSocketServer(ctx); err != nil {
		return nil, err
	}

	go svc.runPollLoop(ctx)

	return svc, nil
}

func (s *Service) Close() error {
	if s == nil {
		return nil
	}
	_ = observability.Flush(context.Background())
	return nil
}

func (s *Service) persistSnapshots() error {
	if s == nil || s.snapshotStore == nil {
		return nil
	}
	s.pollStateMu.Lock()
	snaps := make(map[string]core.UsageSnapshot, len(s.pollState))
	for id, st := range s.pollState {
		if st == nil || !st.hasSnap {
			continue
		}
		snaps[id] = st.lastSnap.DeepClone()
	}
	s.pollStateMu.Unlock()
	return s.snapshotStore.Save(snaps, s.now().UTC())
}

// --- HTTP server ---

func (s *Service) startSocketServer(ctx context.Context) error {
	if strings.TrimSpace(s.cfg.SocketPath) == "" {
		return fmt.Errorf("daemon socket path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(s.cfg.SocketPath), 0o755); err != nil {
		return fmt.Errorf("create daemon socket dir: %w", err)
	}
	if err := EnsureSocketPathAvailable(s.cfg.SocketPath); err != nil {
		return err
	}

	listener, err := net.Listen("unix", s.cfg.SocketPath)
	if err != nil {
		return fmt.Errorf("listen daemon socket: %w", err)
	}
	_ = os.Chmod(s.cfg.SocketPath, 0o600)
	s.infof("socket_listening", "path=%s", s.cfg.SocketPath)

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/v1/poll", s.handlePoll)
	mux.HandleFunc("/v1/read-model", s.handleReadModel)

	server := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 2 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       20 * time.Second,
	}

	go func() {
		<-ctx.Done()
		s.infof("socket_shutdown", "reason=context_done")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
		_ = listener.Close()
		_ = os.Remove(s.cfg.SocketPath)
	}()
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.warnf("socket_server_error", "error=%v", err)
		}
	}()

	return nil
}

func EnsureSocketPathAvailable(socketPath string) error {
	socketPath = strings.TrimSpace(socketPath)
	if socketPath == "" {
		return fmt.Errorf("socket path is empty")
	}

	info, err := os.Stat(socketPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("stat socket path %s: %w", socketPath, err)
	}

	if !socketFileLooksLikeSocket(info) {
		return fmt.Errorf("socket path %s already exists and is not a socket", socketPath)
	}

	dialCtx, cancel := context.WithTimeout(context.Background(), 450*time.Millisecond)
	defer cancel()
	dialer := net.Dialer{Timeout: 450 * time.Millisecond}
	conn, dialErr := dialer.DialContext(dialCtx, "unix", socketPath)
	if dialErr == nil {
		_ = conn.Close()
		if owner := SocketOwnerSummary(socketPath); strings.TrimSpace(owner) != "" {
			return fmt.Errorf("daemon already running on socket %s\nsocket_owner:\n%s", socketPath, owner)
		}
		return fmt.Errorf("daemon already running on socket %s", socketPath)
	}

	if err := os.Remove(socketPath); err != nil {
		return fmt.Errorf("remove stale daemon socket %s: %w", socketPath, err)
	}
	return nil
}

func providersByID() map[string]core.UsageProvider {
	out := make(map[string]core.UsageProvider)
	for _, provider := range providers.AllProviders() {
		out[provider.ID()] = provider
	}
	return out
}
