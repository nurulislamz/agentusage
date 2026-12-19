package webserve

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nurulislamz/agentusage/internal/providers/antigravity"
	"github.com/nurulislamz/agentusage/internal/theme"
)

// Server serves the local web dashboard and snapshot JSON API.
type Server struct {
	mu        sync.Mutex
	addr      string
	authToken string
	basePath  string
	collector *collector

	claudeLogin claudeLoginState
	cursorLogin cursorLogins
}

func NewServer(opts Options) (*Server, error) {
	addr := normalizeListenAddr(opts.ListenAddr)
	token := strings.TrimSpace(opts.AuthToken)
	if err := ValidateExposure(addr, token, opts.AllowPublic); err != nil {
		return nil, err
	}
	basePath, err := normalizeBasePath(opts.BasePath)
	if err != nil {
		return nil, err
	}
	return &Server{
		addr:      addr,
		authToken: token,
		basePath:  basePath,
		collector: newCollector(opts),
	}, nil
}

func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addr
}

func (s *Server) setAddr(addr string) {
	s.mu.Lock()
	s.addr = addr
	s.mu.Unlock()
}

func (s *Server) AuthEnabled() bool {
	return s.authToken != ""
}

// BasePath is the URL prefix the dashboard is mounted at ("" means "/").
func (s *Server) BasePath() string {
	return s.basePath
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/metrics", s.handleMetrics)
	mux.HandleFunc("/api/v1/snapshots", s.handleSnapshots)
	mux.HandleFunc("/api/v1/usage-mode", s.handleUsageMode)
	mux.HandleFunc("/api/v1/theme", s.handleTheme)
	mux.HandleFunc("/api/v1/themes", s.handleTheme)
	mux.HandleFunc("/api/v1/meta", s.handleMeta)
	mux.HandleFunc("/partial/app", s.handleAppFragment)
	mux.HandleFunc("/partial/providers", s.handleProvidersFragment)
	mux.HandleFunc("/actions/theme", s.handleThemeAction)
	mux.HandleFunc("/actions/layout", s.handleLayoutAction)
	mux.HandleFunc("/inspect", s.handleInspect)
	mux.HandleFunc("/actions/usage-mode", s.handleUsageModeAction)
	mux.HandleFunc("/actions/view", s.handleViewAction)
	mux.HandleFunc("/actions/provider", s.handleProviderAction)
	mux.HandleFunc("/actions/providers", s.handleProviderAction)
	mux.HandleFunc("/actions/auth/key", s.handleAuthKey)
	mux.HandleFunc("/actions/auth/claude/start", s.handleClaudeAuthStart)
	mux.HandleFunc("/actions/auth/claude/complete", s.handleClaudeAuthComplete)
	mux.HandleFunc("/actions/auth/cursor/start", s.handleCursorAuthStart)
	mux.HandleFunc("/actions/provider-order", s.handleProviderOrderAction)

	sub, err := fs.Sub(uiFS, "ui")
	if err != nil {
		mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "ui assets missing"})
		})
		return s.withBasePath(mux)
	}
	fileServer := noCacheUI(http.FileServer(http.FS(sub)))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			s.handleShell(w, r)
			return
		}
		fileServer.ServeHTTP(w, r)
	})
	h := s.withBasePath(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Printf("webserve: %s %s from %s (Host: %q)", r.Method, r.URL.RequestURI(), r.RemoteAddr, r.Host)
		h.ServeHTTP(w, r)
	})
}

func (s *Server) withBasePath(h http.Handler) http.Handler {
	if s.basePath == "" {
		return h
	}
	stripped := http.StripPrefix(s.basePath, h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if path == s.basePath {
			http.Redirect(w, r, s.basePath+"/", http.StatusMovedPermanently)
			return
		}
		if path != s.basePath+"/" && !strings.HasPrefix(path, s.basePath+"/") {
			http.NotFound(w, r)
			return
		}
		stripped.ServeHTTP(w, r)
	})
}

// noCacheUI disables browser caching of the embedded SPA so serve upgrades
// are visible after a normal reload.
func noCacheUI(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) ListenAndServe(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.Addr())
	if err != nil {
		return fmt.Errorf("serve: listen %s: %w", s.Addr(), err)
	}
	s.setAddr(ln.Addr().String())

	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       20 * time.Second,
		// Must exceed collector fetchTimeout (12s) plus encode time. A matching
		// 20s write deadline previously aborted the snapshots response just as
		// the collector returned, which left the UI on the loading splash.
		WriteTimeout: 60 * time.Second,
		IdleTimeout:  60 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ln)
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	case err := <-errCh:
		return err
	}
}

func (s *Server) checkAuth(w http.ResponseWriter, r *http.Request) bool {
	if s.authToken == "" {
		return true
	}
	header := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if !strings.HasPrefix(header, prefix) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="agentusage-serve"`)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "missing bearer token"})
		return false
	}
	got := strings.TrimSpace(strings.TrimPrefix(header, prefix))
	if subtle.ConstantTimeCompare([]byte(got), []byte(s.authToken)) != 1 {
		w.Header().Set("WWW-Authenticate", `Bearer realm="agentusage-serve", error="invalid_token"`)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid bearer token"})
		return false
	}
	return true
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	source := string(s.collector.source)
	if s.collector.demo {
		source = "demo"
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"status": "ok",
		"source": source,
	})
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	antigravity.WritePrometheusMetrics(w)
}

func (s *Server) handleSnapshots(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !s.checkAuth(w, r) {
		return
	}
	refresh := r.URL.Query().Get("refresh") == "1"
	accountID := strings.TrimSpace(r.URL.Query().Get("account_id"))
	if accountID == "" {
		accountID = strings.TrimSpace(r.URL.Query().Get("account"))
	}
	env, err := s.collector.envelopeRefresh(refresh, accountID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, env)
}

func (s *Server) handleUsageMode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !s.checkAuth(w, r) {
		return
	}
	if !isAllowedOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin request forbidden"})
		return
	}
	var body struct {
		UsageMode string `json:"usage_mode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && err.Error() != "EOF" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	env, err := s.applyUsageMode(body.UsageMode)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, env)
}

func (s *Server) handleTheme(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		if !s.checkAuth(w, r) {
			return
		}
		activeName := theme.ActiveTheme().Name
		writeJSON(w, http.StatusOK, map[string]any{
			"active": activeName,
			"themes": theme.AvailableThemeNames(),
		})
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !s.checkAuth(w, r) {
		return
	}
	if !isAllowedOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin request forbidden"})
		return
	}
	var body struct {
		Theme     string `json:"theme"`
		Backward  bool   `json:"backward"`
		Reverse   bool   `json:"reverse"`
		Prev      bool   `json:"prev"`
		Direction string `json:"direction"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && err.Error() != "EOF" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	backward := body.Backward || body.Reverse || body.Prev ||
		strings.EqualFold(strings.TrimSpace(body.Direction), "backward") ||
		strings.EqualFold(strings.TrimSpace(body.Direction), "prev") ||
		r.URL.Query().Get("backward") == "1" ||
		r.URL.Query().Get("backward") == "true" ||
		r.URL.Query().Get("prev") == "1" ||
		r.URL.Query().Get("prev") == "true" ||
		strings.EqualFold(r.URL.Query().Get("direction"), "backward") ||
		strings.EqualFold(r.URL.Query().Get("direction"), "prev")
	env, err := s.applyTheme(strings.TrimSpace(body.Theme), backward)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, env)
}

func (s *Server) handleMeta(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !s.checkAuth(w, r) {
		return
	}
	env, err := s.collector.envelope()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"agentusage_version":       env.AgentUsageVersion,
		"source":                   env.Source,
		"time_window":              env.TimeWindow,
		"theme":                    env.Theme,
		"refresh_interval_seconds": env.RefreshIntervalSeconds,
		"catalog":                  env.Catalog,
		"available_themes":         theme.AvailableThemeNames(),
		"auth_required":            s.AuthEnabled(),
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func isAllowedOrigin(r *http.Request) bool {
	// Reject explicit cross-site fetch metadata from browsers
	if strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") {
		return false
	}

	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		// Non-browser or same-origin requests without Origin header
		return true
	}

	u, err := url.Parse(origin)
	if err != nil {
		return false
	}

	originHost := u.Hostname()
	if originHost == "localhost" || originHost == "127.0.0.1" || originHost == "::1" {
		return true
	}

	reqHost := r.Host
	if host, _, err := net.SplitHostPort(reqHost); err == nil {
		reqHost = host
	}
	return strings.EqualFold(originHost, reqHost)
}
