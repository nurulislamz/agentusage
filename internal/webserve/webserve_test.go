package webserve

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/view"
)

// start returns a server on an empty home folder, or in demo mode.
func start(t *testing.T, opts Options, change func(*config.Config)) *Server {
	t.Helper()
	log.SetOutput(io.Discard)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("PATH", filepath.Join(home, "bin")+":/usr/bin:/bin")
	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", filepath.Join(home, "bin"))
	for _, name := range []string{"CODEX_CONFIG_DIR", "CURSOR_CONFIG_DIR", "ANTIGRAVITY_CONFIG_DIR", "AGENTUSAGE_THEME_DIR"} {
		t.Setenv(name, "")
	}
	opts.Config = config.DefaultConfig()
	if change != nil {
		if err := config.Modify(change); err != nil {
			t.Fatal(err)
		}
		opts.Config, _ = config.Load()
	}
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// unsupported sets up accounts of providers that don't exist. Polling them
// gives an error at once, without a network.
func unsupported(ids ...string) func(*config.Config) {
	return func(cfg *config.Config) {
		cfg.AutoDetect = false
		for _, id := range ids {
			cfg.Accounts = append(cfg.Accounts, core.AccountConfig{ID: id, Provider: "old"})
		}
	}
}

func ask(s *Server, method, path, body string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	return w
}

// want checks an answer: its status, and what is in the body or, after "!", not.
func want(t *testing.T, s *Server, method, path, body string, status int, texts ...string) string {
	t.Helper()
	w := ask(s, method, path, body)
	if w.Code != status {
		t.Fatalf("%s %s %s: status %d, want %d: %s", method, path, body, w.Code, status, w.Body)
	}
	for _, text := range texts {
		if text, not := strings.CutPrefix(text, "!"); strings.Contains(w.Body.String(), text) == not {
			t.Errorf("%s %s %s: contains %q = %v in\n%s", method, path, body, text, not, w.Body)
		}
	}
	return w.Body.String()
}

func envelope(t *testing.T, s *Server, path string) (env Envelope) {
	t.Helper()
	if err := json.Unmarshal([]byte(want(t, s, "GET", path, "", 200)), &env); err != nil {
		t.Fatal(err)
	}
	return env
}

func ids(accounts []view.Account) string {
	var out []string
	for _, a := range accounts {
		out = append(out, a.AccountID)
	}
	return strings.Join(out, " ")
}

func TestNewChecksOptions(t *testing.T) {
	for _, tc := range []struct {
		opts Options
		err  string
	}{
		{Options{}, ""},
		{Options{ListenAddr: "localhost:1"}, ""},
		{Options{ListenAddr: "[::1]:1"}, ""},
		{Options{ListenAddr: "127.0.0.1"}, ""},
		{Options{ListenAddr: " :8080 "}, "AGENTUSAGE_SERVE_TOKEN"},
		{Options{ListenAddr: "0.0.0.0:8080", AuthToken: " "}, "--allow-public"},
		{Options{ListenAddr: "10.0.0.5:8080"}, "refusing"},
		{Options{ListenAddr: "example.com:8080"}, "refusing"},
		{Options{ListenAddr: ":8080", AuthToken: "s3cret"}, ""},
		{Options{ListenAddr: ":8080", AllowPublic: true}, ""},
		{Options{Source: " Direct "}, ""},
		{Options{Source: "file"}, "unsupported source"},
		{Options{BasePath: "/a/b"}, "invalid base path"},
		{Options{BasePath: ".."}, "invalid base path"},
		{Options{BasePath: "/../secret"}, "invalid base path"},
		{Options{BasePath: "/a b"}, "invalid base path"},
		{Options{BasePath: "/{a}"}, "invalid base path"},
	} {
		tc.opts.Demo = true
		if _, err := New(tc.opts); (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
			t.Errorf("New(%+v) = %v, want %q", tc.opts, err, tc.err)
		}
	}
	for in, want := range map[string]string{"": "", "/": "", "/usage": "/usage", " usage/ ": "/usage"} {
		if s, err := New(Options{Demo: true, BasePath: in}); err != nil || s.BasePath != want || s.ListenAddr != "127.0.0.1:8080" {
			t.Errorf("base path %q: %+v, %v; want %q", in, s, err, want)
		}
	}
}

func TestSnapshotsAPI(t *testing.T) {
	s := start(t, Options{Demo: true, Version: "v-test"}, func(cfg *config.Config) {
		cfg.Theme, cfg.UI.RefreshIntervalSeconds = "Tokyo Night", 15
		cfg.Accounts = []core.AccountConfig{{ID: "real-account", Provider: "codex"}}
	})
	raw := want(t, s, "GET", "/api/v1/snapshots?refresh=1&account_id=x", "", 200, "!real-account", "!plan_type", "!metrics", `"used_percent":38`)
	var env Envelope
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		t.Fatal(err)
	}
	if env.SchemaVersion != "1" || env.AgentUsageVersion != "v-test" || env.Source != "demo" || env.Theme != "Tokyo Night" || env.UsageMode != "remaining" ||
		env.ThemeTokens.Name != "Tokyo Night" || len(env.AvailableThemes) < 20 || env.RefreshIntervalSeconds != 15 || env.Error != "" || time.Since(env.GeneratedAt) > time.Minute {
		t.Errorf("envelope: %+v", env)
	}
	if got := ids(env.Views); got != "antigravity claude-code codex-cli codex-work cursor-ide" {
		t.Errorf("accounts: %s", got)
	}
	want(t, s, "GET", "/healthz", "", 200, `{"source":"demo","status":"ok"}`)
	want(t, s, "POST", "/api/v1/snapshots", "", 405)

	empty := start(t, Options{}, func(cfg *config.Config) { cfg.AutoDetect = false })
	want(t, empty, "GET", "/api/v1/snapshots", "", 200, `"views":[]`, `"error":"No usage snapshots found`, `"source":"auto"`)
	want(t, empty, "GET", "/partial/app", "", 200, "No usage data yet", "No usage snapshots found", "providers", "!--demo")
	want(t, empty, "GET", "/partial/providers", "", 200, "No accounts configured.")
}

func TestToken(t *testing.T) {
	s := start(t, Options{Demo: true, AuthToken: "s3cret"}, nil)
	for _, tc := range []struct {
		path, header string
		status       int
	}{
		{"/healthz", "", 200}, {"/", "", 200}, {"/app.js", "", 200},
		{"/api/v1/snapshots", "", 401}, {"/partial/app", "", 401}, {"/partial/providers", "Basic s3cret", 401},
		{"/partial/app", "Bearer s3cre", 401}, {"/partial/app", "Bearer s3cret", 200}, {"/api/v1/snapshots", "Bearer  s3cret ", 200},
	} {
		if w := ask(s, "GET", tc.path, "", "Authorization", tc.header); w.Code != tc.status || (w.Header().Get("WWW-Authenticate") != "") != (tc.status == 401) {
			t.Errorf("%s with %q: %d, want %d", tc.path, tc.header, w.Code, tc.status)
		}
	}
	for _, path := range []string{"theme", "usage-mode", "providers", "provider-order", "auth/start", "auth/finish"} {
		want(t, s, "POST", "/actions/"+path, "", 401, `{"error":"missing bearer token"}`)
	}
}

func TestCrossOriginPostsAreRefused(t *testing.T) {
	s := start(t, Options{Demo: true}, nil)
	for _, tc := range []struct {
		header, value string
		status        int
	}{
		{"Sec-Fetch-Site", "cross-site", 403}, {"Origin", "http://evil.com", 403}, {"Origin", "null", 403},
		{"Sec-Fetch-Site", "same-origin", 200}, {"Origin", "http://example.com", 200}, {"X-Nothing", "", 200},
	} {
		if w := ask(s, "POST", "/actions/usage-mode", "", tc.header, tc.value); w.Code != tc.status {
			t.Errorf("%s: %s gives %d, want %d", tc.header, tc.value, w.Code, tc.status)
		}
	}
}

func TestBasePathAndFiles(t *testing.T) {
	s := start(t, Options{Demo: true, BasePath: "/usage"}, nil)
	want(t, s, "GET", "/", "", 404)
	if w := ask(s, "GET", "/usage", ""); w.Code/100 != 3 || w.Header().Get("Location") != "/usage/" {
		t.Errorf("GET /usage: %d to %q", w.Code, w.Header().Get("Location"))
	}
	// Behind a prefix, only relative links work.
	shell := want(t, s, "GET", "/usage/", "", 200, `<meta name="theme-color" content="#282828">`, "--bg:#282828")
	rooted := regexp.MustCompile(`(href|src|hx-get|hx-post)="/|"/(partial|actions|api)/`)
	for _, page := range []string{shell, want(t, s, "GET", "/usage/app.js", "", 200), want(t, s, "GET", "/usage/partial/app", "", 200), want(t, s, "GET", "/usage/partial/providers", "", 200)} {
		if m := rooted.FindString(page); m != "" {
			t.Errorf("not relative: %s", m)
		}
	}
	for _, path := range []string{"app.css", "htmx.min.js", "logo.svg", "healthz", "api/v1/snapshots"} {
		if w := ask(s, "GET", "/usage/"+path, ""); w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d, Cache-Control %q", path, w.Code, w.Header().Get("Cache-Control"))
		}
	}
	want(t, s, "GET", "/usage/nothing", "", 404)
	// Every icon that the pages use exists.
	pages := shell + want(t, s, "GET", "/usage/partial/app", "", 200) + want(t, s, "GET", "/usage/partial/providers", "", 200)
	for _, m := range regexp.MustCompile(`href="#(i-\w+)"`).FindAllStringSubmatch(pages, -1) {
		if !strings.Contains(shell, `<symbol id="`+m[1]+`"`) {
			t.Errorf("no icon %s", m[1])
		}
	}
}

func TestPage(t *testing.T) {
	s := start(t, Options{Demo: true}, nil)
	page := want(t, s, "GET", "/partial/app", "", 200, `hx-trigger="every 30s"`, "color-scheme:dark", ">Claude Code CLI<", ">1 AGENT<", ">2 AGENTS<", ">WARNING<", ">ALL OK<",
		`data-account="claude-code"`, ">Max 5<", `width:62.0%`, ">62% left<", `hx-get="partial/app?refresh=1&amp;account_id=claude-code"`, ">0 seconds ago<",
		`<div class="error">Sign-in expired. Run codex login.</div>`, "5 accounts · auto-refresh 30s", "!toast", "!ZgotmplZ", "!providers-content")
	if n := strings.Count(page, `<span class="pool-name">Usage</span>`); n != 1 {
		t.Errorf("the two Claude windows are in %d rows", n)
	}
	want(t, s, "GET", "/partial/app?q=codex", "", 200, "codex-work", "!claude-code", "2 accounts")
	want(t, s, "GET", "/partial/app?q=%3Cb%3E", "", 200, "No accounts match “&lt;b&gt;”", "0 accounts")
	want(t, s, "GET", "/partial/app?refresh=1", "", 200, ">Refreshed all accounts<")
	want(t, s, "GET", "/partial/app?refresh=1&account_id=codex-cli", "", 200, ">Refreshed codex-cli<")
	want(t, s, "GET", "/partial/app?refresh=1&account_id=codex-cli&toast=Signed+in", "", 200, ">Signed in<")

	want(t, s, "POST", "/actions/usage-mode", "q=claude", 200, ">Showing used quota<", ">38% used<", "!codex-cli")
	want(t, s, "POST", "/actions/usage-mode", "", 200, ">Showing remaining quota<", ">62% left<")
	want(t, s, "POST", "/actions/theme", "theme=cupertino+light", 200, ">Theme: Cupertino Light<", "color-scheme:light", "<option selected>Cupertino Light</option>")
	if _, err := os.Stat(config.Path()); !os.IsNotExist(err) {
		t.Errorf("demo mode wrote the settings: %v", err)
	}
}

func TestPollsWhenNeeded(t *testing.T) {
	s := start(t, Options{}, unsupported("a", "b", "hidden"))
	if err := config.Modify(func(cfg *config.Config) {
		cfg.Dashboard.Providers = []config.DashboardProviderConfig{{AccountID: "hidden"}}
	}); err != nil {
		t.Fatal(err)
	}
	readings := func() (out []string) {
		for _, snap := range s.engine.Snapshots(s.settings()) {
			out = append(out, fmt.Sprintf("%s:%s:%d", snap.AccountID, snap.Status, snap.Timestamp.UnixNano()))
		}
		return out
	}
	// Accounts without a reading are polled before the first answer.
	if env := envelope(t, s, "/api/v1/snapshots"); ids(env.Views) != "a b" || env.Views[0].Badge != "ERROR" || env.Views[0].Error != "unsupported provider old" {
		t.Fatalf("first answer: %+v", env.Views)
	}
	first := readings()
	want(t, s, "GET", "/partial/app", "", 200, ">a<", ">ATTENTION<", "2 accounts · 2 need attention")
	if again := readings(); !slices.Equal(again, first) || !strings.HasPrefix(again[2], "hidden:UNKNOWN:") {
		t.Errorf("polled without a reason: %v, then %v", first, again)
	}
	// A refresh polls one account, or all.
	want(t, s, "GET", "/partial/app?refresh=1&account_id=b", "", 200)
	second := readings()
	if second[0] != first[0] || second[1] == first[1] || second[2] != first[2] {
		t.Errorf("refresh of b: %v, then %v", first, second)
	}
	envelope(t, s, "/api/v1/snapshots?refresh=1")
	third := readings()
	if third[0] == second[0] || third[1] == second[1] || third[2] != second[2] {
		t.Errorf("refresh of all: %v, then %v", second, third)
	}
	// Showing an account polls it, because its reading may be old.
	want(t, s, "POST", "/actions/providers", "op=show&account_id=b", 200)
	if fourth := readings(); fourth[0] != third[0] || fourth[1] == third[1] {
		t.Errorf("show: %v, then %v", third, fourth)
	}
	// Other processes see the readings, unless the source is "direct".
	if _, err := os.Stat(config.SnapshotsPath()); err != nil {
		t.Error(err)
	}
	direct := start(t, Options{Source: "direct"}, unsupported("a"))
	if env := envelope(t, direct, "/api/v1/snapshots"); env.Source != "direct" || env.Views[0].Badge != "ERROR" {
		t.Errorf("direct: %+v", env)
	}
	if _, err := os.Stat(config.SnapshotsPath()); !os.IsNotExist(err) {
		t.Errorf("direct wrote the readings: %v", err)
	}
	// "daemon" leaves polling to others, but not a refresh.
	daemon := start(t, Options{Source: "daemon"}, unsupported("a"))
	if env := envelope(t, daemon, "/api/v1/snapshots"); env.Views[0].Badge != "…" {
		t.Errorf("daemon: %+v", env.Views)
	}
	if env := envelope(t, daemon, "/api/v1/snapshots?refresh=1&account=a"); env.Views[0].Badge != "ERROR" {
		t.Errorf("daemon after a refresh: %+v", env.Views)
	}
}

func TestSettingsAreReadAgain(t *testing.T) {
	s := start(t, Options{}, unsupported("a"))
	want(t, s, "POST", "/actions/theme", "theme=nord", 200, "Theme: Nord")
	want(t, s, "POST", "/actions/usage-mode", "", 200)
	if cfg, err := config.Load(); err != nil || cfg.Theme != "Nord" || cfg.Dashboard.UsageMode != "used" {
		t.Errorf("saved %q, %q: %v", cfg.Theme, cfg.Dashboard.UsageMode, err)
	}
	unsupported("b")(&s.Config) // not what the server uses
	if err := config.Modify(unsupported("c")); err != nil {
		t.Fatal(err)
	}
	if env := envelope(t, s, "/api/v1/snapshots"); ids(env.Views) != "a c" {
		t.Errorf("accounts: %s", ids(env.Views))
	}
	if err := os.WriteFile(config.Path(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if env := envelope(t, s, "/api/v1/snapshots"); ids(env.Views) != "a c" || env.Theme != "Nord" {
		t.Errorf("with broken settings: %s in %s", ids(env.Views), env.Theme)
	}
	want(t, s, "POST", "/actions/usage-mode", "", 500, `{"error":"config: read`)
}

func TestProvidersPanel(t *testing.T) {
	s := start(t, Options{}, func(cfg *config.Config) {
		unsupported("box-b", "box-a", "box-c")(cfg)
		cfg.Accounts = append(cfg.Accounts, core.AccountConfig{ID: "cur", Provider: "cursor", ProviderPaths: map[string]string{"config_dir": t.TempDir()}})
		cfg.Dashboard.Providers = []config.DashboardProviderConfig{{AccountID: "box-a"}}
	})
	if err := config.SaveOAuthToken("box-c", config.OAuthToken{AccessToken: "x"}); err != nil {
		t.Fatal(err)
	}
	row := func(page, id string) string {
		_, rest, _ := strings.Cut(page, `<span class="panel-name">`+id+`</span>`)
		out, _, _ := strings.Cut(rest, `class="panel-name"`)
		return out
	}
	page := want(t, s, "GET", "/partial/providers", "", 200, `id="providers-content" hx-swap-oob="true"`, `class="handle"`)
	if r := row(page, "box-b"); !strings.Contains(r, `value="hide" hx-post="actions/providers?account_id=box-b"`) || !strings.Contains(r, ">Refresh<") || !strings.Contains(r, ">ERROR<") || strings.Contains(r, "Re-Auth") {
		t.Errorf("box-b: %s", r)
	}
	if r := row(page, "box-a"); !strings.Contains(r, `value="show"`) || !strings.Contains(r, ">HIDDEN<") || strings.Contains(r, ">Refresh<") {
		t.Errorf("box-a: %s", r)
	}
	if r := row(page, "cur"); !strings.Contains(r, `data-reauth="cursor"`) || !strings.Contains(r, `class="signin small" data-account="cur" hidden`) {
		t.Errorf("cur: %s", r)
	}
	places := func(page string, texts ...string) {
		t.Helper()
		last := -1
		for _, text := range texts {
			if at := strings.Index(page, text); at <= last {
				t.Errorf("%q at %d, not after %d", text, at, last)
			} else {
				last = at
			}
		}
	}
	// Fully shown providers come first, and shown accounts in them.
	places(page, `data-provider="cursor"`, `data-provider="old"`, ">box-b<", ">box-c<", ">box-a<")
	page = want(t, s, "POST", "/actions/provider-order", "order=old|gone||old", 200, "!providers-content", "!toast")
	places(page, ">old<", ">Cursor IDE<")
	places(want(t, s, "GET", "/partial/providers", "", 200), `data-provider="old"`, `data-provider="cursor"`)
	want(t, s, "POST", "/actions/provider-order", "order=|", 400, "empty order")

	// Hide, show and remove change both the dashboard and the open panel.
	want(t, s, "POST", "/actions/providers?account_id=box-b", "op=hide", 200, ">Hidden: box-b<", `id="providers-content"`, `!data-account="box-b"`)
	page = want(t, s, "POST", "/actions/providers?account_id=box-a", "op=show", 200, ">Visible: box-a<", `data-account="box-a"`)
	if r := row(page, "box-a"); !strings.Contains(r, ">ERROR<") {
		t.Errorf("box-a wasn't polled when it was shown: %s", r)
	}
	want(t, s, "POST", "/actions/providers?account_id=box-c", "op=delete", 200, ">Removed: box-c<", "!>box-c<")
	cfg, err := config.Load()
	if err != nil || slices.ContainsFunc(cfg.Accounts, func(a core.AccountConfig) bool { return a.ID == "box-c" }) || !cfg.Hidden("box-c") || !cfg.Hidden("box-b") || cfg.Hidden("box-a") || len(cfg.Dashboard.Providers) != 3 {
		t.Errorf("settings: %+v, %v", cfg, err)
	}
	if creds, _ := config.LoadCredentials(); len(creds.OAuth) != 0 {
		t.Errorf("the sign-in of a removed account is still there: %v", creds.OAuth)
	}
	for _, bad := range []string{"op=nuke&account_id=box-b", "op=hide", "account_id=box-b"} {
		want(t, s, "POST", "/actions/providers", bad, 400, "needs an account_id")
	}
}

func TestClaudeNote(t *testing.T) {
	start(t, Options{}, nil)
	snap := core.NewUsageSnapshot("claude_code", "me")
	check := func(want string) {
		t.Helper()
		if got := claudeNote(snap); (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("note %q, want %q", got, want)
		}
	}
	check("quota unavailable")
	snap.SetQuota("usage_five_hour", "5h", 50, time.Time{})
	check("Claude Code's login")
	if err := config.SaveOAuthToken("claude-code", config.OAuthToken{AccessToken: "x"}); err != nil {
		t.Fatal(err)
	}
	check("")
	snap.Message = "run `agentusage login claude`"
	check("quota unavailable")
}

func TestServe(t *testing.T) {
	s := start(t, Options{}, unsupported("a"))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, ln) }()
	resp, err := http.Get("http://" + ln.Addr().String() + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != `{"source":"auto","status":"ok"}`+"\n" {
		t.Errorf("healthz: %s", body)
	}
	for deadline := time.Now().Add(5 * time.Second); s.engine.Snapshots(s.settings())[0].Timestamp.IsZero(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no polls in the background")
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still serving")
	}

	// "daemon" leaves polling to others.
	s = start(t, Options{Source: "daemon"}, unsupported("a"))
	if ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := s.Serve(ctx, ln); err != nil || !s.engine.Snapshots(s.settings())[0].Timestamp.IsZero() {
		t.Errorf("source daemon: %v, or it polled", err)
	}
}

// signIn returns a server with a box per provider, whose tools are scripts.
func signIn(t *testing.T, agy, codex, cursor string) (s *Server, home string) {
	t.Helper()
	s = start(t, Options{}, func(*config.Config) {})
	home = os.Getenv("HOME")
	for path, text := range map[string]string{
		"bin/agy":   "#!/bin/sh\n" + agy,
		"bin/codex": "#!/bin/sh\n" + codex,
		".local/share/cursor-agent/versions/2026.01.01-a/cursor-agent": "#!/bin/sh\nexit 9",
		".local/share/cursor-agent/versions/2026.02.01-b/cursor-agent": "#!/bin/sh\n" + cursor,
		".agy-containers/work/.gemini/antigravity-cli/token":           "old",
		".codex-containers/work/.codex/auth.json":                      "old",
		".agent-containers/work/.cursor/cli-config.json":               "{}",
	} {
		path = filepath.Join(home, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return s, home
}

func contents(t *testing.T, elem ...string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(elem...))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

func TestSignInWithPastedCode(t *testing.T) {
	s, home := signIn(t, `case "$AGY_CLI_FORCE_FILE_TOKEN_STORAGE" in true|TRUE|1) ;; *) echo "Error: file token storage unset"; exit 1 ;; esac
echo "Open: https://accounts.google.com/o/oauth2/auth?state=x"
read code
case "$code" in
good) printf 'Select a plan:\n  1. pro\nEnter plan number (1-1, or q to cancel): '; read plan ;;
two) printf 'Select a plan:\n  1. pro\n  2. work\nEnter plan number (1-2, or q to cancel): '; read plan ;;
*) echo "Error: token exchange failed"; exit 1 ;;
esac
echo "new $plan" > "$HOME/.gemini/antigravity-cli/token"`, "", "")
	box := filepath.Join(home, ".agy-containers/work/.gemini/antigravity-cli/token")
	const begin, finish, account = "/actions/auth/start", "/actions/auth/finish", "account_id=antigravity-work"

	want(t, s, "POST", begin, account, 200, `"paste":true`, `"url":"https://accounts.google.com/o/oauth2/auth?state=x"`)
	soon, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	w := httptest.NewRecorder()
	if s.Handler().ServeHTTP(w, httptest.NewRequestWithContext(soon, "POST", finish+"?"+account, nil)); !strings.Contains(w.Body.String(), `"status":"pending"`) {
		t.Errorf("before the user approved: %s", w.Body)
	}
	want(t, s, "POST", finish, account+"&code=bad", 502, `"token exchange failed"`)
	if got := contents(t, box); got != "old" {
		t.Errorf("token after a wrong code: %q", got)
	}
	want(t, s, "POST", begin, account, 200)
	replaced := s.logins["antigravity-work"]
	want(t, s, "POST", begin, account, 200)
	select {
	case <-replaced.done:
	default:
		t.Error("starting again left the earlier command running")
	}
	want(t, s, "POST", finish, account+"&code=good%0Aextra", 400, "single line")
	want(t, s, "POST", finish, account+"&code=good", 200, "signed_in")
	if got := contents(t, box); got != "new 1" {
		t.Errorf("token %q, want the only plan picked", got)
	}
	want(t, s, "POST", begin, account, 200)
	want(t, s, "POST", finish, account+"&code=two", 200, `"plans":["pro","work"]`, `"status":"choose"`)
	want(t, s, "POST", finish, account+"&code=2", 200, "signed_in")
	if got := contents(t, box); got != "new 2" {
		t.Errorf("token %q, want the chosen plan", got)
	}
	want(t, s, "POST", begin, account, 200)
	running := s.logins["antigravity-work"]
	s.Close()
	if err := running.err; err == nil || !strings.Contains(err.Error(), "replaced") {
		t.Errorf("Close left the command running: %v", err)
	}
}

func TestClosingEndsTheChildrenOfASignIn(t *testing.T) {
	s, _ := signIn(t, `/bin/sleep 9 & echo "https://accounts.google.com/"; wait`, "", "")
	want(t, s, "POST", "/actions/auth/start", "account_id=antigravity-work", 200)
	started := time.Now()
	if s.Close(); time.Since(started) > 3*time.Second {
		t.Error("a child of the command kept running")
	}
}

func TestSignInToCodexKeepsTheOldLogin(t *testing.T) {
	s, home := signIn(t, "", `printf 'open \033[94mhttps://auth.openai.com/codex/device\033[0m\n   \033[94mABCD-12345\033[0m\n'
while [ ! -e "$HOME/approve" ]; do sleep 0.02; done
[ "$(cat "$HOME/approve")" = yes ] || { echo denied; exit 1; }
echo new > "$CODEX_HOME/auth.json"`, "")
	dir := filepath.Join(home, ".codex-containers/work/.codex")
	for _, tc := range []struct {
		approve, answer, auth string
		status                int
	}{{"no", "denied", "old", 502}, {"yes", "signed_in", "new", 200}} {
		_ = os.Remove(filepath.Join(home, "approve"))
		want(t, s, "POST", "/actions/auth/start", "account_id=codex-work", 200, `"code":"ABCD-12345"`, `"url":"https://auth.openai.com/codex/device"`)
		if got := contents(t, dir, "auth.json"); got != "old" {
			t.Errorf("auth.json during the sign-in: %q", got)
		}
		if err := os.WriteFile(filepath.Join(home, "approve"), []byte(tc.approve), 0o600); err != nil {
			t.Fatal(err)
		}
		want(t, s, "POST", "/actions/auth/finish", "account_id=codex-work", tc.status, tc.answer)
		if got := contents(t, dir, "auth.json"); got != tc.auth {
			t.Errorf("auth.json after %q: %q, want %q", tc.approve, got, tc.auth)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".reauth-*")); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestSignInToCursorUsesNewestInstallAndBoxHome(t *testing.T) {
	s, home := signIn(t, "", "", `echo "link: https://cursor.com/loginDeepControl?uuid=1"; echo done > "$HOME/.cursor/signed-in"`)
	want(t, s, "POST", "/actions/auth/start", "account_id=cursor-work", 200, `"url":"https://cursor.com/loginDeepControl?uuid=1"`, `"paste":false`)
	want(t, s, "POST", "/actions/auth/finish", "account_id=cursor-work", 200, "signed_in")
	contents(t, home, ".agent-containers/work/.cursor/signed-in")
}

func TestAntigravitySignInForcesFileTokenStorage(t *testing.T) {
	spec, err := loginCommandFor(core.AccountConfig{
		ID: "antigravity-work", Provider: "antigravity",
		ConfigDir: "/tmp/boxes/work/.gemini/antigravity-cli",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(spec.env, "HOME=/tmp/boxes/work") {
		t.Errorf("HOME: %v", spec.env)
	}
	if !slices.Contains(spec.env, "AGY_CLI_FORCE_FILE_TOKEN_STORAGE=true") {
		t.Errorf("missing file-token force: %v", spec.env)
	}
}

func TestSignInRefuses(t *testing.T) {
	s, home := signIn(t, `echo "https://evil.example/login"; echo nope`, "", "")
	for path, text := range map[string]string{".claude.json": "{}", "bin/claude": "#!/bin/sh\n"} {
		if err := os.WriteFile(filepath.Join(home, path), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const begin, finish = "/actions/auth/start", "/actions/auth/finish"
	want(t, s, "POST", begin, "account_id=antigravity-work", 502, "without a link: no output")
	want(t, s, "POST", begin, "account_id=nope", 400, "no browser sign-in")
	want(t, s, "POST", finish, "account_id=codex-work&code=x", 400, "expired")
	want(t, s, "POST", begin, "account_id=claude-code", 200, "https://claude.ai/oauth/authorize")
	want(t, s, "POST", finish, "account_id=claude-code&code=", 400, "paste the code")
	s.logins["claude-code"].started = time.Now().Add(-loginTTL - time.Second)
	want(t, s, "POST", finish, "account_id=claude-code&code=x", 400, "expired")
	if _, err := loginCommandFor(core.AccountConfig{ID: "x", Provider: "cursor", ConfigDir: "/elsewhere"}); err == nil || !strings.Contains(err.Error(), "can't tell") {
		t.Errorf("unknown folder: %v", err)
	}
	want(t, start(t, Options{Demo: true}, nil), "POST", begin, "account_id=codex-cli", 400, "demo mode")
}
