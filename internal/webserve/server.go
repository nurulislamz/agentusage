// Package webserve is the web dashboard and its JSON API.
package webserve

import (
	"bytes"
	"cmp"
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/engine"
	"github.com/nurulislamz/agentusage/internal/providers"
	"github.com/nurulislamz/agentusage/internal/theme"
	"github.com/nurulislamz/agentusage/internal/view"
)

//go:embed ui page.tmpl
var files embed.FS

// Options configures a Server.
type Options struct {
	ListenAddr  string // default 127.0.0.1:8080
	BasePath    string // URL prefix such as "/agentusage"
	AuthToken   string // asked for when set
	AllowPublic bool   // listen on any address without a token
	Source      string // "auto"; "direct" doesn't share readings; "daemon" leaves polling to others
	Demo        bool   // made-up accounts
	Version     string
	Config      config.Config // used in demo mode and while the settings can't be read
}

// Server is the dashboard. Close it when done.
type Server struct {
	Options
	engine *engine.Engine // nil in demo mode

	mu     sync.Mutex // guards Config and logins
	logins map[string]*login
}

func New(opts Options) (*Server, error) {
	opts.ListenAddr = cmp.Or(strings.TrimSpace(opts.ListenAddr), "127.0.0.1:8080")
	opts.AuthToken = strings.TrimSpace(opts.AuthToken)
	if opts.AuthToken == "" && !opts.AllowPublic && !isLoopback(opts.ListenAddr) {
		return nil, fmt.Errorf("serve: refusing to listen on %q without auth token.\n"+
			"  Choose one:\n"+
			"    1. export AGENTUSAGE_SERVE_TOKEN=<secret> to enable Bearer auth, OR\n"+
			"    2. bind to loopback only:  --listen 127.0.0.1:8080, OR\n"+
			"    3. pass --allow-public if you have a network-level firewall in place", opts.ListenAddr)
	}
	prefix := strings.Trim(strings.TrimSpace(opts.BasePath), "/")
	if strings.ContainsAny(prefix, "/{} \t") || prefix == "." || prefix == ".." {
		return nil, fmt.Errorf("serve: invalid base path %q (use a single segment like /agentusage)", opts.BasePath)
	}
	if opts.BasePath = ""; prefix != "" {
		opts.BasePath = "/" + prefix
	}
	opts.Source = cmp.Or(strings.ToLower(strings.TrimSpace(opts.Source)), "auto")
	if !slices.Contains([]string{"auto", "direct", "daemon"}, opts.Source) {
		return nil, fmt.Errorf("unsupported source %q (use auto, direct, or daemon)", opts.Source)
	}
	s := &Server{Options: opts, logins: map[string]*login{}}
	if opts.Demo {
		s.Source = "demo"
		s.Config.Accounts, s.Config.AutoDetectedAccounts, s.Config.Dashboard.Providers = nil, nil, nil
		return s, nil
	}
	path := config.SnapshotsPath()
	if opts.Source == "direct" {
		path = ""
	}
	s.engine = engine.New(path, opts.Config.Interval())
	return s, nil
}

// isLoopback reports whether addr is only reachable from this machine. ":port"
// means every interface, and a name other than localhost could be anything.
func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	return host == "localhost" || net.ParseIP(host).IsLoopback()
}

// Serve answers requests, and polls the accounts, until ctx ends.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	if s.engine != nil && s.Source != "daemon" {
		go s.engine.Run(ctx)
	}
	// Requests may wait for a poll or a sign-in, so allow them a while.
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: time.Minute}
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(ln) }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
		wait, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(wait) // whatever still runs by then ends with the process
		return nil
	}
}

// Close ends running sign-ins and polls.
func (s *Server) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range s.logins {
		l.stop()
	}
	if s.engine != nil {
		s.engine.Close()
	}
}

// handler answers a request. Its error becomes a JSON answer.
type handler func(w http.ResponseWriter, r *http.Request) error

// statusError is an error with an HTTP status other than 500.
type statusError struct {
	code int
	msg  string
}

func (e statusError) Error() string { return e.msg }

func badRequest(msg string) error { return statusError{http.StatusBadRequest, msg} }

func (h handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if err := h(w, r); err != nil {
		code := http.StatusInternalServerError
		if se := (statusError{}); errors.As(err, &se) {
			code = se.code
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
	}
}

// private asks for the bearer token, if there is one.
func (s *Server) private(h handler) handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if s.AuthToken == "" || ok && subtle.ConstantTimeCompare([]byte(strings.TrimSpace(token)), []byte(s.AuthToken)) == 1 {
			return h(w, r)
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="agentusage-serve"`)
		if ok {
			return statusError{http.StatusUnauthorized, "invalid bearer token"}
		}
		return statusError{http.StatusUnauthorized, "missing bearer token"}
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", handler(func(w http.ResponseWriter, _ *http.Request) error {
		return writeJSON(w, map[string]string{"status": "ok", "source": s.Source})
	}))
	mux.Handle("GET /{$}", handler(func(w http.ResponseWriter, _ *http.Request) error {
		return render(w, "shell", struct {
			theme.Theme
			CanAddBox bool
		}{theme.Get(s.settings().Theme), s.canAddBox()})
	}))
	ui, _ := fs.Sub(files, "ui")
	mux.Handle("GET /", handler(func(w http.ResponseWriter, r *http.Request) error {
		http.FileServerFS(ui).ServeHTTP(w, r)
		return nil
	}))
	for pattern, h := range map[string]handler{
		"GET /api/v1/snapshots":        s.handleSnapshots,
		"GET /partial/app":             s.handleApp,
		"GET /partial/providers":       s.handleProviders,
		"POST /actions/theme":          s.handleTheme,
		"POST /actions/usage-mode":     s.handleUsageMode,
		"POST /actions/providers":      s.handleProvider,
		"POST /actions/provider-order": s.handleProviderOrder,
		"POST /actions/auth/start":     s.handleAuthStart,
		"POST /actions/auth/finish":    s.handleAuthFinish,
		"POST /actions/boxes/add":      s.handleBoxAdd,
	} {
		mux.Handle(pattern, s.private(h))
	}
	root := http.Handler(mux)
	if s.BasePath != "" {
		prefixed := http.NewServeMux()
		prefixed.Handle(s.BasePath+"/", http.StripPrefix(s.BasePath, mux))
		root = prefixed
	}
	root = http.NewCrossOriginProtection().Handler(root)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Printf("webserve: %s %s from %s (Host: %q)", r.Method, r.URL.RequestURI(), r.RemoteAddr, r.Host)
		root.ServeHTTP(w, r)
	})
}

// param is one trimmed query or form value.
func param(r *http.Request, name string) string { return strings.TrimSpace(r.FormValue(name)) }

func writeJSON(w http.ResponseWriter, v any) error {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
	return nil
}

// settings returns the saved settings, or the last ones that could be read.
func (s *Server) settings() config.Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Demo {
		if cfg, err := config.Load(); err == nil {
			s.Config = cfg
		}
	}
	return s.Config
}

// modify changes the saved settings, or just this server's in demo mode.
func (s *Server) modify(change func(*config.Config)) error {
	if !s.Demo {
		return config.Modify(change)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg := s.Config
	cfg.Dashboard.Providers = slices.Clone(cfg.Dashboard.Providers) // other requests may be reading it
	change(&cfg)
	s.Config = cfg
	return nil
}

// state returns the settings and readings to answer with. It polls first when
// the request asks for that, or an account has no reading yet.
func (s *Server) state(r *http.Request) (config.Config, []core.UsageSnapshot) {
	cfg := s.settings()
	if s.Demo {
		return cfg, demoSnapshots()
	}
	snaps := s.engine.Snapshots(cfg)
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	if param(r, "refresh") == "1" {
		s.engine.Poll(ctx, cmp.Or(param(r, "account_id"), param(r, "account")), true)
	} else if s.Source != "daemon" && slices.ContainsFunc(snaps, func(snap core.UsageSnapshot) bool {
		return snap.Timestamp.IsZero() && !cfg.Hidden(snap.AccountID)
	}) {
		s.engine.Poll(ctx, "", false)
	} else {
		return cfg, snaps
	}
	return cfg, s.engine.Snapshots(cfg)
}

// Envelope is the answer of GET /api/v1/snapshots.
type Envelope struct {
	SchemaVersion          string         `json:"schema_version"`
	GeneratedAt            time.Time      `json:"generated_at"`
	AgentUsageVersion      string         `json:"agentusage_version"`
	Source                 string         `json:"source"`
	Theme                  string         `json:"theme"`
	RefreshIntervalSeconds int            `json:"refresh_interval_seconds"`
	UsageMode              string         `json:"usage_mode"`
	ThemeTokens            theme.Theme    `json:"theme_tokens"`
	AvailableThemes        []string       `json:"available_themes,omitempty"`
	Error                  string         `json:"error,omitempty"`
	Views                  []view.Account `json:"views"`
}

func (s *Server) envelope(cfg config.Config, snaps []core.UsageSnapshot) Envelope {
	env := Envelope{
		SchemaVersion: "1", GeneratedAt: time.Now().UTC(), AgentUsageVersion: s.Version, Source: s.Source,
		Theme: cfg.Theme, ThemeTokens: theme.Get(cfg.Theme), UsageMode: cfg.Dashboard.UsageMode,
		RefreshIntervalSeconds: cfg.UI.RefreshIntervalSeconds, Views: view.Accounts(cfg, snaps),
	}
	for _, t := range theme.All() {
		env.AvailableThemes = append(env.AvailableThemes, t.Name)
	}
	if len(snaps) == 0 {
		env.Error = "No usage snapshots found: no provider accounts are set up or detected."
	}
	return env
}

func (s *Server) handleSnapshots(w http.ResponseWriter, r *http.Request) error {
	return writeJSON(w, s.envelope(s.state(r)))
}

var templates = template.Must(template.New("").Funcs(template.FuncMap{
	"pools": func(gauges []view.Gauge) [][]view.Gauge {
		return split(gauges, func(g view.Gauge) string { return g.Title })
	},
	"worst": func(accounts []view.Account) view.Tone {
		for _, tone := range []view.Tone{view.ToneCrit, view.ToneWarn} {
			if slices.ContainsFunc(accounts, func(a view.Account) bool { return a.Tone == tone }) {
				return tone
			}
		}
		return view.ToneOK
	},
	"light": func(hex string) bool {
		rgb, _ := strconv.ParseUint(strings.TrimPrefix(hex, "#"), 16, 24)
		return 0.2126*float64(rgb>>16)+0.7152*float64(rgb>>8&0xff)+0.0722*float64(rgb&0xff) > 140
	},
}).ParseFS(files, "page.tmpl"))

// split cuts items into runs with the same key.
func split[T any](items []T, key func(T) string) (runs [][]T) {
	for i, item := range items {
		if i == 0 || key(item) != key(items[i-1]) {
			runs = append(runs, nil)
		}
		runs[len(runs)-1] = append(runs[len(runs)-1], item)
	}
	return runs
}

// render runs the template before it answers, so that an error in it doesn't
// leave half a page.
func render(w http.ResponseWriter, name string, data any) error {
	var page bytes.Buffer
	if err := templates.ExecuteTemplate(&page, name, data); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = page.WriteTo(w)
	return nil
}

// writeApp answers with the dashboard, and with the open providers panel if
// that changed too.
func (s *Server) writeApp(w http.ResponseWriter, r *http.Request, toast string, withPanel bool) error {
	cfg, snaps := s.state(r)
	page := struct {
		Envelope
		Filter, Toast    string
		Groups           [][]view.Account // by provider
		Total, Attention int
		Panel            []*panelGroup
		CanAddBox        bool
	}{Envelope: s.envelope(cfg, snaps), Filter: param(r, "q"), Toast: toast, CanAddBox: s.canAddBox()}
	accounts := view.Filter(page.Views, page.Filter)
	page.Groups, page.Total = split(accounts, func(a view.Account) string { return a.ProviderID }), len(accounts)
	for _, a := range accounts {
		if a.Tone == view.ToneCrit {
			page.Attention++
		}
	}
	if withPanel {
		page.Panel = panel(cfg, snaps)
	}
	return render(w, "app", page)
}

func (s *Server) handleApp(w http.ResponseWriter, r *http.Request) error {
	toast := param(r, "toast")
	if toast == "" && param(r, "refresh") == "1" {
		toast = "Refreshed " + cmp.Or(param(r, "account_id"), "all accounts")
	}
	return s.writeApp(w, r, toast, false)
}

func (s *Server) handleTheme(w http.ResponseWriter, r *http.Request) error {
	name := theme.Get(param(r, "theme")).Name
	if err := s.modify(func(cfg *config.Config) { cfg.Theme = name }); err != nil {
		return err
	}
	return s.writeApp(w, r, "Theme: "+name, false)
}

func (s *Server) handleUsageMode(w http.ResponseWriter, r *http.Request) error {
	mode := config.UsageModeUsed
	if s.settings().Dashboard.UsageMode == mode {
		mode = config.UsageModeRemaining
	}
	if err := s.modify(func(cfg *config.Config) { cfg.Dashboard.UsageMode = mode }); err != nil {
		return err
	}
	return s.writeApp(w, r, "Showing "+mode+" quota", false)
}

// panelGroup is one provider in the providers panel, which also lists the
// hidden accounts.
type panelGroup struct {
	ID, Name string
	Known    bool   // and so has a browser sign-in
	Note     string // why to sign in
	Accounts []panelAccount
	shown    int
}

type panelAccount struct {
	view.Account
	Hidden bool
}

func panel(cfg config.Config, snaps []core.UsageSnapshot) []*panelGroup {
	byID := map[string]*panelGroup{}
	var groups []*panelGroup
	for _, snap := range snaps {
		g := byID[snap.ProviderID]
		if g == nil {
			provider, known := providers.Get(snap.ProviderID)
			g = &panelGroup{ID: provider.ID, Name: provider.Name, Known: known}
			byID[g.ID], groups = g, append(groups, g)
		}
		hidden := cfg.Hidden(snap.AccountID)
		g.Accounts = append(g.Accounts, panelAccount{view.Build(cfg, snap), hidden})
		if !hidden {
			g.shown++
			if g.ID == "claude_code" {
				g.Note = claudeNote(snap)
			}
		}
	}
	for _, g := range groups {
		key := func(a panelAccount) string { return strconv.FormatBool(a.Hidden) + a.AccountID } // "false" sorts first
		slices.SortFunc(g.Accounts, func(a, b panelAccount) int { return strings.Compare(key(a), key(b)) })
	}
	// Those the user didn't put in order go by the share that is shown.
	slices.SortFunc(groups, func(a, b *panelGroup) int {
		return cmp.Or(cmp.Compare(b.shown*len(a.Accounts), a.shown*len(b.Accounts)), strings.Compare(a.Name, b.Name))
	})
	view.SortBy(groups, cfg.Dashboard.ProviderOrder, func(g *panelGroup) string { return g.ID })
	return groups
}

// claudeNote says why to sign in to Claude, if there is a reason.
func claudeNote(snap core.UsageSnapshot) string {
	if _, live := snap.Metrics["usage_five_hour"]; !live || strings.Contains(snap.Message, "login claude") {
		return "Live 5h/7d quota unavailable — sign in to Claude"
	} else if !providers.ClaudeSignedIn() {
		return "Using Claude Code's login, which stops updating when it expires"
	}
	return ""
}

func (s *Server) handleProviders(w http.ResponseWriter, r *http.Request) error {
	return render(w, "providers", panel(s.state(r)))
}

func (s *Server) handleProviderOrder(w http.ResponseWriter, r *http.Request) error {
	var order []string
	for id := range strings.SplitSeq(param(r, "order"), "|") {
		if id != "" && !slices.Contains(order, id) {
			order = append(order, id)
		}
	}
	if len(order) == 0 {
		return badRequest("empty order")
	}
	if err := s.modify(func(cfg *config.Config) { cfg.Dashboard.ProviderOrder = order }); err != nil {
		return err
	}
	return s.writeApp(w, r, "", false)
}

// handleProvider hides, shows or removes an account.
func (s *Server) handleProvider(w http.ResponseWriter, r *http.Request) error {
	op, id := param(r, "op"), param(r, "account_id")
	toast := map[string]string{"hide": "Hidden: ", "show": "Visible: ", "delete": "Removed: "}[op]
	if toast == "" || id == "" {
		return badRequest("needs an account_id and an op: hide, show or delete")
	}
	if err := s.modify(func(cfg *config.Config) {
		if op == "delete" {
			drop := func(a core.AccountConfig) bool { return a.ID == id }
			cfg.Accounts, cfg.AutoDetectedAccounts = slices.DeleteFunc(cfg.Accounts, drop), slices.DeleteFunc(cfg.AutoDetectedAccounts, drop)
		}
		// A removed account stays hidden, or detection would bring it back.
		entry := config.DashboardProviderConfig{AccountID: id, Enabled: op == "show"}
		list := cfg.Dashboard.Providers
		if i := slices.IndexFunc(list, func(p config.DashboardProviderConfig) bool { return p.AccountID == id }); i >= 0 {
			list[i] = entry
		} else {
			cfg.Dashboard.Providers = append(list, entry)
		}
	}); err != nil {
		return err
	}
	if op == "delete" && !s.Demo {
		_ = config.DeleteOAuthToken(id) // the account is gone either way
	}
	if op == "show" {
		r.Form.Set("refresh", "1") // hidden accounts aren't polled
	}
	return s.writeApp(w, r, toast+id, true)
}

func demoSnapshots() []core.UsageSnapshot {
	const day = 24 * time.Hour
	now := time.Now().UTC()
	account := func(provider, id, plan string) core.UsageSnapshot {
		snap := core.NewUsageSnapshot(provider, id)
		snap.Status = core.StatusOK
		snap.SetAttribute("plan_type", plan)
		return snap
	}
	cursor := account("cursor", "cursor-ide", "Pro")
	cursor.SetQuota("plan_percent_used", "monthly", 82.75, now.Add(11*day+17*time.Hour))
	cursor.SetQuota("plan_auto_percent_used", "monthly", 88, now.Add(11*day+17*time.Hour))
	cursor.SetQuota("plan_api_percent_used", "monthly", 52, now.Add(11*day+17*time.Hour))
	claude := account("claude_code", "claude-code", "Max 5")
	claude.SetQuota("usage_five_hour", "5h", 62, now.Add(2*time.Hour+15*time.Minute))
	claude.SetQuota("usage_seven_day", "7d", 46, now.Add(4*day+time.Hour))
	codex := account("codex", "codex-cli", "Plus")
	codex.SetQuota("rate_limit_primary", "5h", 3, now.Add(48*time.Minute))
	codex.SetQuota("rate_limit_secondary", "7d", 69, now.Add(5*day+2*time.Hour))
	antigravity := account("antigravity", "antigravity", "Pro")
	antigravity.SetQuota("quota_gemini_5h", "5h", 78, now.Add(3*time.Hour))
	antigravity.SetQuota("quota_gemini_weekly", "7d", 60, now.Add(4*day))
	expired := account("codex", "codex-work", "Team")
	expired.Status, expired.Message = core.StatusAuth, "Sign-in expired. Run codex login."
	return []core.UsageSnapshot{antigravity, claude, codex, expired, cursor}
}
