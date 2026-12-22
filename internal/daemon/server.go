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
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers"
	"github.com/nurulislamz/agentusage/internal/version"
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

// socketFileLooksLikeSocket reports whether an existing path could be a unix
// domain socket. Windows materializes AF_UNIX sockets as regular files that
// never report os.ModeSocket, so there any non-directory may be a (stale)
// socket and the dial-probe in EnsureSocketPathAvailable decides.
func socketFileLooksLikeSocket(info os.FileInfo) bool {
	if runtime.GOOS == "windows" {
		return !info.IsDir()
	}
	return info.Mode()&os.ModeSocket != 0
}

func (s *Service) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":                 "ok",
		"daemon_version":         strings.TrimSpace(version.Version),
		"api_version":            APIVersion,
		"provider_registry_hash": ProviderRegistryHash(),
	})
}

func (s *Service) handlePoll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	wait := r.URL.Query().Get("wait") == "1"
	force := r.URL.Query().Get("force") == "1"
	accountID := strings.TrimSpace(r.URL.Query().Get("account_id"))
	if wait {
		s.pollProvidersTargeted(r.Context(), accountID, true, force)
		writeJSON(w, http.StatusOK, map[string]any{"status": "polled"})
		return
	}
	s.RequestPoll()
	writeJSON(w, http.StatusOK, map[string]any{"status": "kicked"})
}

func (s *Service) handleReadModel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req ReadModelRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("decode read-model request: %v", err))
		return
	}

	if len(req.Accounts) == 0 {
		configReq, configErr := buildReadModelRequestFromConfigFunc()
		if configErr != nil || len(configReq.Accounts) == 0 {
			writeJSON(w, http.StatusOK, ReadModelResponse{Snapshots: map[string]core.UsageSnapshot{}})
			return
		}
		configReq.Refresh = req.Refresh
		req = configReq
	}

	snapshots := s.computeReadModel(req)
	writeJSON(w, http.StatusOK, ReadModelResponse{Snapshots: snapshots})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func (s *Service) infof(event, format string, args ...any) {
	if s == nil || !s.cfg.Verbose {
		return
	}
	if strings.TrimSpace(format) == "" {
		log.Printf("daemon level=info event=%s", event)
		return
	}
	log.Printf("daemon level=info event=%s %s", event, fmt.Sprintf(format, args...))
}

func (s *Service) warnf(event, format string, args ...any) {
	if s == nil || !s.cfg.Verbose {
		return
	}
	if strings.TrimSpace(format) == "" {
		log.Printf("daemon level=warn event=%s", event)
		return
	}
	log.Printf("daemon level=warn event=%s %s", event, fmt.Sprintf(format, args...))
}

func (s *Service) shouldLog(key string, interval time.Duration) bool {
	if s == nil {
		return false
	}
	return s.logThrottle.Allow(key, interval, time.Now())
}

func (s *Service) computeReadModel(req ReadModelRequest) map[string]core.UsageSnapshot {
	templates := ReadModelTemplatesFromRequest(req, disabledAccountsFromConfigFunc())
	if len(templates) == 0 {
		return map[string]core.UsageSnapshot{}
	}

	s.pollStateMu.Lock()
	defer s.pollStateMu.Unlock()

	for accountID := range templates {
		state := s.pollState[accountID]
		if state == nil || !state.hasSnap {
			continue
		}
		templates[accountID] = state.lastSnap.DeepClone()
	}
	return templates
}

// ProviderRegistryHash returns a stable fingerprint for the set of registered providers.
func ProviderRegistryHash() string {
	all := providers.AllProviders()
	if len(all) == 0 {
		return ""
	}

	rawIDs := make([]string, 0, len(all))
	for _, provider := range all {
		id := strings.TrimSpace(provider.ID())
		if id == "" {
			id = strings.TrimSpace(provider.Spec().ID)
		}
		rawIDs = append(rawIDs, id)
	}
	ids := core.SortedCompactStrings(rawIDs)
	if len(ids) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.Join(ids, ",")))
	return hex.EncodeToString(sum[:])
}

const snapshotStoreVersion = 1

type snapshotFile struct {
	Version   int                           `json:"version"`
	UpdatedAt time.Time                     `json:"updated_at"`
	Snapshots map[string]core.UsageSnapshot `json:"snapshots"`
}

// SnapshotStore persists the latest UsageSnapshot per account in a single JSON file.
type SnapshotStore struct {
	path string
	mu   sync.Mutex
}

func NewSnapshotStore(path string) *SnapshotStore {
	return &SnapshotStore{path: path}
}

// Load reads the latest snapshots from disk. A missing file returns an empty map
// and nil error.
func (s *SnapshotStore) Load() (map[string]core.UsageSnapshot, error) {
	if s == nil || s.path == "" {
		return map[string]core.UsageSnapshot{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]core.UsageSnapshot{}, nil
		}
		return nil, fmt.Errorf("read snapshots file %s: %w", s.path, err)
	}
	var file snapshotFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("parse snapshots file %s: %w", s.path, err)
	}
	if file.Snapshots == nil {
		return map[string]core.UsageSnapshot{}, nil
	}
	return file.Snapshots, nil
}

// Save atomically writes the full snapshot map to disk with mode 0600.
func (s *SnapshotStore) Save(snapshots map[string]core.UsageSnapshot, updatedAt time.Time) error {
	if s == nil || s.path == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if snapshots == nil {
		snapshots = map[string]core.UsageSnapshot{}
	}
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	payload, err := json.MarshalIndent(snapshotFile{
		Version:   snapshotStoreVersion,
		UpdatedAt: updatedAt.UTC(),
		Snapshots: snapshots,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal snapshots file: %w", err)
	}
	payload = append(payload, '\n')

	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create snapshots dir %s: %w", dir, err)
	}
	if err := core.WriteFileAtomic(s.path, payload); err != nil {
		return fmt.Errorf("write snapshots file %s: %w", s.path, err)
	}
	return nil
}
