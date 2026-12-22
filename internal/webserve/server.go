package webserve

import (
	"cmp"
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/antigravity"
	"github.com/nurulislamz/agentusage/internal/providers/claude_code"
	"github.com/nurulislamz/agentusage/internal/theme"
	"github.com/nurulislamz/agentusage/internal/view"
)

const (
	schemaVersion     = "1"
	defaultListenAddr = "127.0.0.1:8080"
)

//go:embed ui/*
var uiFS embed.FS

// Options configures a Server.
type Options struct {
	ListenAddr  string
	AuthToken   string
	Source      string // auto | direct | daemon
	Version     string
	Demo        bool
	AllowPublic bool
	BasePath    string                   // URL prefix, e.g. "/agentusage". Empty means "/".
	Config      *config.Config           // nil means the defaults
	Collect     func() (Envelope, error) // optional override for tests
	Now         func() time.Time
}

// Envelope is the JSON payload served at GET /api/v1/snapshots.
type Envelope struct {
	SchemaVersion          string         `json:"schema_version"`
	GeneratedAt            time.Time      `json:"generated_at"`
	AgentUsageVersion      string         `json:"agentusage_version"`
	Source                 string         `json:"source"`
	Theme                  string         `json:"theme"`
	RefreshIntervalSeconds int            `json:"refresh_interval_seconds"`
	UsageMode              string         `json:"usage_mode"`
	OkCount                int            `json:"ok_count"`
	WarnCount              int            `json:"warn_count"`
	ErrCount               int            `json:"err_count"`
	ProviderCount          int            `json:"provider_count"`
	Catalog                []CatalogEntry `json:"catalog"`
	ThemeTokens            theme.Theme    `json:"theme_tokens"`
	AvailableThemes        []string       `json:"available_themes,omitempty"`
	Error                  string         `json:"error,omitempty"`
	Views                  []view.Account `json:"views"`
	// Snapshots is what Views was built from. It stays in-process: the JSON
	// carries quotas, not raw provider data.
	Snapshots []core.UsageSnapshot `json:"-"`
}

// CatalogEntry is a display-name lookup for a registered provider.
type CatalogEntry struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Server serves the local web dashboard and snapshot JSON API.
type Server struct {
	authToken string
	basePath  string
	collector *collector

	mu            sync.Mutex // guards the fields below
	addr          string
	claudeLogin   *claude_code.ClaudeLogin
	claudeStarted time.Time
	cursorLogins  map[string]context.CancelFunc // in-flight `agent login` by account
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
	c := newCollector(opts)
	if !slices.Contains([]string{"auto", "direct", "daemon"}, c.source) {
		return nil, fmt.Errorf("unsupported source %q (use auto, direct, or daemon)", c.source)
	}
	return &Server{addr: addr, authToken: token, basePath: basePath, collector: c, cursorLogins: map[string]context.CancelFunc{}}, nil
}

func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addr
}

func (s *Server) AuthEnabled() bool { return s.authToken != "" }

// BasePath is the URL prefix the dashboard is mounted at ("" means "/").
func (s *Server) BasePath() string { return s.basePath }

// handler answers one request; a returned error becomes a JSON error response.
type handler func(w http.ResponseWriter, r *http.Request) error

// statusError is an error with its own HTTP status (others are 500).
type statusError struct {
	code int
	msg  string
}

func (e statusError) Error() string { return e.msg }

func badRequest(msg string) error { return statusError{http.StatusBadRequest, msg} }

// open serves h for the listed methods without authentication.
func open(h handler, methods ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := error(statusError{http.StatusMethodNotAllowed, "method not allowed"})
		if slices.Contains(methods, r.Method) {
			err = h(w, r)
		}
		if err != nil {
			code := http.StatusInternalServerError
			if se := (statusError{}); errors.As(err, &se) {
				code = se.code
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		}
	}
}

// private is open plus the bearer token, and an origin check on POST.
func (s *Server) private(h handler, methods ...string) http.HandlerFunc {
	return open(func(w http.ResponseWriter, r *http.Request) error {
		if err := s.checkAuth(w, r); err != nil {
			return err
		}
		if r.Method == http.MethodPost && !isAllowedOrigin(r) {
			return statusError{http.StatusForbidden, "cross-origin request forbidden"}
		}
		return h(w, r)
	}, methods...)
}

func (s *Server) Handler() http.Handler {
	const get, head, post = http.MethodGet, http.MethodHead, http.MethodPost
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", open(s.handleHealth, get))
	mux.HandleFunc("/metrics", open(s.handleMetrics, get, head))
	mux.HandleFunc("/api/v1/snapshots", s.private(s.handleSnapshots, get))
	mux.HandleFunc("/api/v1/usage-mode", s.private(s.handleUsageMode, post))
	mux.HandleFunc("/api/v1/theme", s.private(s.handleTheme, get, post))
	mux.HandleFunc("/api/v1/themes", s.private(s.handleTheme, get, post))
	mux.HandleFunc("/api/v1/meta", s.private(s.handleMeta, get))
	mux.HandleFunc("/partial/app", s.private(s.handleAppFragment, get))
	mux.HandleFunc("/partial/providers", s.private(s.handleProvidersFragment, get))
	mux.HandleFunc("/actions/theme", s.private(s.handleThemeAction, post))
	mux.HandleFunc("/actions/usage-mode", s.private(s.handleUsageModeAction, post))
	mux.HandleFunc("/actions/provider", s.private(s.handleProviderAction, post))
	mux.HandleFunc("/actions/providers", s.private(s.handleProviderAction, post))
	mux.HandleFunc("/actions/provider-order", s.private(s.handleProviderOrderAction, post))
	mux.HandleFunc("/actions/auth/key", s.private(s.handleAuthKey, post))
	mux.HandleFunc("/actions/auth/claude/start", s.private(s.handleClaudeAuthStart, post))
	mux.HandleFunc("/actions/auth/claude/complete", s.private(s.handleClaudeAuthComplete, post))
	mux.HandleFunc("/actions/auth/cursor/start", s.private(s.handleCursorAuthStart, post))
	mux.HandleFunc("/{$}", open(s.handleShell, get, head))

	sub, _ := fs.Sub(uiFS, "ui")
	files := http.FileServerFS(sub)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// Never cached, so an upgraded server shows after a normal reload.
		w.Header().Set("Cache-Control", "no-store")
		files.ServeHTTP(w, r)
	})

	root := mux
	if s.basePath != "" {
		root = http.NewServeMux()
		root.Handle(s.basePath+"/", http.StripPrefix(s.basePath, mux))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Printf("webserve: %s %s from %s (Host: %q)", r.Method, r.URL.RequestURI(), r.RemoteAddr, r.Host)
		root.ServeHTTP(w, r)
	})
}

func (s *Server) ListenAndServe(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.Addr())
	if err != nil {
		return fmt.Errorf("serve: listen %s: %w", s.Addr(), err)
	}
	s.mu.Lock()
	s.addr = ln.Addr().String()
	s.mu.Unlock()

	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       20 * time.Second,
		// Must exceed the collector's fetchTimeout (12s) plus encode time, or
		// the snapshots response is cut off just as the collector returns.
		WriteTimeout: 60 * time.Second,
		IdleTimeout:  60 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	case err := <-errCh:
		return err
	}
}

func (s *Server) checkAuth(w http.ResponseWriter, r *http.Request) error {
	if s.authToken == "" {
		return nil
	}
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		w.Header().Set("WWW-Authenticate", `Bearer realm="agentusage-serve"`)
		return statusError{http.StatusUnauthorized, "missing bearer token"}
	}
	if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(got)), []byte(s.authToken)) != 1 {
		w.Header().Set("WWW-Authenticate", `Bearer realm="agentusage-serve", error="invalid_token"`)
		return statusError{http.StatusUnauthorized, "invalid bearer token"}
	}
	return nil
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) error {
	source := s.collector.source
	if s.collector.demo {
		source = "demo"
	}
	return writeJSON(w, map[string]string{"status": "ok", "source": source})
}

func (s *Server) handleMetrics(w http.ResponseWriter, _ *http.Request) error {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	antigravity.WritePrometheusMetrics(w)
	return nil
}

func (s *Server) handleSnapshots(w http.ResponseWriter, r *http.Request) error {
	env, err := s.collector.envelopeRefresh(param(r, "refresh") == "1", cmp.Or(param(r, "account_id"), param(r, "account")))
	if err != nil {
		return err
	}
	return writeJSON(w, env)
}

func (s *Server) handleUsageMode(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		UsageMode string `json:"usage_mode"`
	}
	if err := decodeBody(r, &body); err != nil {
		return err
	}
	env, err := s.applyUsageMode(body.UsageMode)
	if err != nil {
		return err
	}
	return writeJSON(w, env)
}

func (s *Server) handleTheme(w http.ResponseWriter, r *http.Request) error {
	if r.Method == http.MethodGet {
		return writeJSON(w, map[string]any{"active": theme.ActiveTheme().Name, "themes": theme.AvailableThemeNames()})
	}
	var body struct {
		Theme     string `json:"theme"`
		Backward  bool   `json:"backward"`
		Reverse   bool   `json:"reverse"`
		Prev      bool   `json:"prev"`
		Direction string `json:"direction"`
	}
	if err := decodeBody(r, &body); err != nil {
		return err
	}
	env, err := s.applyTheme(body.Theme, body.Backward || body.Reverse || body.Prev || isBackward(body.Direction) || wantsBackward(r))
	if err != nil {
		return err
	}
	return writeJSON(w, env)
}

func (s *Server) handleMeta(w http.ResponseWriter, _ *http.Request) error {
	env, err := s.collector.envelope()
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]any{
		"agentusage_version":       env.AgentUsageVersion,
		"source":                   env.Source,
		"theme":                    env.Theme,
		"refresh_interval_seconds": env.RefreshIntervalSeconds,
		"catalog":                  env.Catalog,
		"available_themes":         env.AvailableThemes,
		"auth_required":            s.AuthEnabled(),
	})
}

// param is one trimmed query or form value.
func param(r *http.Request, name string) string { return strings.TrimSpace(r.FormValue(name)) }

func isBackward(v string) bool {
	return slices.Contains([]string{"backward", "prev", "true", "1"}, strings.ToLower(strings.TrimSpace(v)))
}

// wantsBackward reads the theme direction from query or form values.
func wantsBackward(r *http.Request) bool {
	return isBackward(param(r, "direction")) || isBackward(param(r, "backward")) || isBackward(param(r, "prev"))
}

func decodeBody(r *http.Request, out any) error {
	if err := json.NewDecoder(r.Body).Decode(out); err != nil && !errors.Is(err, io.EOF) {
		return badRequest("invalid json")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, v any) error {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
	return nil
}

// isAllowedOrigin rejects cross-site browser requests; requests without an
// Origin header (same-origin or non-browser) pass.
func isAllowedOrigin(r *http.Request) bool {
	if strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") {
		return false
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	host := u.Hostname()
	return slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, host) ||
		strings.EqualFold(host, (&url.URL{Host: r.Host}).Hostname())
}

// IsLoopbackAddr reports whether addr ("host:port" or a bare host) binds only
// to a loopback interface. ":port" means all interfaces, and hostnames other
// than "localhost" count as public because they can't be resolved up front.
func IsLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	return host == "localhost" || net.ParseIP(host).IsLoopback()
}

// ValidateExposure refuses a non-loopback bind without a bearer token, unless
// the operator opts in with allowPublic.
func ValidateExposure(addr, authToken string, allowPublic bool) error {
	if strings.TrimSpace(authToken) != "" || allowPublic || IsLoopbackAddr(addr) {
		return nil
	}
	return fmt.Errorf(
		"serve: refusing to listen on %q without auth token.\n"+
			"  Choose one:\n"+
			"    1. export AGENTUSAGE_SERVE_TOKEN=<secret> to enable Bearer auth, OR\n"+
			"    2. bind to loopback only:  --listen 127.0.0.1:8080, OR\n"+
			"    3. pass --allow-public if you have a network-level firewall in place",
		addr,
	)
}

func normalizeListenAddr(addr string) string {
	return cmp.Or(strings.TrimSpace(addr), defaultListenAddr)
}

var basePathRe = regexp.MustCompile(`^/?([^/\s]+)/*$`)

// normalizeBasePath returns a single-segment URL prefix with no trailing slash.
// Empty and "/" mean the app is served at root (returned as "").
func normalizeBasePath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if strings.Trim(p, "/") == "" {
		return "", nil
	}
	m := basePathRe.FindStringSubmatch(p)
	if m == nil || m[1] == "." || m[1] == ".." || strings.ContainsAny(m[1], "{}") {
		return "", fmt.Errorf("serve: invalid base path %q (use a single segment like /agentusage)", p)
	}
	return "/" + m[1], nil
}
