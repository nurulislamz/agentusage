package webserve

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

func testServer(t *testing.T, opts Options) *Server {
	t.Helper()
	if opts.ListenAddr == "" {
		opts.ListenAddr = "127.0.0.1:0"
	}
	if opts.Collect == nil && !opts.Demo {
		opts.Demo = true
	}
	opts.Version = "test"
	srv, err := NewServer(opts)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return srv
}

func TestHealthz(t *testing.T) {
	srv := testServer(t, Options{Demo: true})
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	var body map[string]string
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["status"] != "ok" || body["source"] != "demo" {
		t.Errorf("healthz body = %+v", body)
	}
}

func TestSnapshotsJSONCarriesOnlyQuotas(t *testing.T) {
	srv := testServer(t, Options{
		Collect: func() (Envelope, error) {
			snap := core.NewUsageSnapshot("codex", "personal")
			snap.Status = core.StatusOK
			snap.Metrics["today_cost"] = core.Metric{Used: f64(1.25), Unit: "USD"}
			return Envelope{Source: "demo", Snapshots: []core.UsageSnapshot{snap}}, nil
		},
	})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/snapshots", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body %s", w.Code, w.Body.String())
	}
	raw := w.Body.String()
	var env Envelope
	if err := json.NewDecoder(w.Body).Decode(&env); err != nil {
		t.Fatal(err)
	}
	if env.SchemaVersion != schemaVersion || env.AgentUsageVersion != "test" {
		t.Errorf("schema=%q version=%q", env.SchemaVersion, env.AgentUsageVersion)
	}
	if len(env.Views) != 1 || env.Views[0].AccountID != "personal" {
		t.Fatalf("views = %+v", env.Views)
	}
	for _, private := range []string{"sk-secret", "today_cost", "metrics"} {
		if strings.Contains(raw, private) {
			t.Errorf("JSON leaks %q: %s", private, raw)
		}
	}
}

func TestSnapshotsRequiresAuth(t *testing.T) {
	srv := testServer(t, Options{Demo: true, AuthToken: "s3cret"})
	handler := srv.Handler()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/snapshots", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", w.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/snapshots", nil)
	req.Header.Set("Authorization", "Bearer s3cret")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("authed status = %d, want 200", w.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/healthz", nil)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("healthz should stay open, got %d", w.Code)
	}
}

func TestStaticAssets(t *testing.T) {
	srv := testServer(t, Options{Demo: true})
	for _, path := range []string{"/app.css", "/app.js", "/htmx.min.js"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("%s status = %d", path, w.Code)
		}
	}
}

func TestNewServerRejectsPublicBind(t *testing.T) {
	if _, err := NewServer(Options{ListenAddr: ":8080", Demo: true}); err == nil {
		t.Fatal("expected public bind without token to fail")
	}
}

func TestDemoSnapshotsShape(t *testing.T) {
	snaps := demoSnapshots(time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC))
	if len(snaps) < 4 {
		t.Fatalf("expected several demo providers, got %d", len(snaps))
	}
	seen := map[string]bool{}
	for _, snap := range snaps {
		if snap.ProviderID == "" || snap.AccountID == "" {
			t.Fatalf("incomplete snapshot: %+v", snap)
		}
		seen[snap.ProviderID] = true
	}
	for _, id := range []string{"claude_code", "cursor", "codex", "antigravity"} {
		if !seen[id] {
			t.Errorf("missing demo provider %s", id)
		}
	}
}

func TestListenAndServeLoopback(t *testing.T) {
	srv := testServer(t, Options{Demo: true, ListenAddr: "127.0.0.1:0"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe(ctx) }()

	deadline := time.Now().Add(2 * time.Second)
	var addr string
	for time.Now().Before(deadline) {
		addr = srv.Addr()
		host, port, err := net.SplitHostPort(addr)
		if err == nil && host == "127.0.0.1" && port != "0" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	resp, err := http.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("healthz: %v (addr=%s)", err, addr)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz status = %d", resp.StatusCode)
	}
	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("ListenAndServe: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ListenAndServe did not return after cancel")
	}
}

func TestActions_CSRF_OriginProtection(t *testing.T) {
	srv := testServer(t, Options{Demo: true})
	handler := srv.Handler()

	for _, path := range []string{"/actions/usage-mode", "/actions/theme"} {
		for _, tc := range []struct {
			name   string
			header string
			val    string
			want   int
		}{
			{"cross-site", "Sec-Fetch-Site", "cross-site", http.StatusForbidden},
			{"evil origin", "Origin", "http://evil.com", http.StatusForbidden},
			{"localhost", "Origin", "http://localhost:8080", http.StatusOK},
			{"loopback", "Origin", "http://127.0.0.1:8080", http.StatusOK},
		} {
			req := httptest.NewRequest(http.MethodPost, path, nil)
			req.Header.Set(tc.header, tc.val)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Errorf("%s %s: status = %d, want %d", path, tc.name, w.Code, tc.want)
			}
		}
	}
}

func TestThemeActionCyclesAndSelects(t *testing.T) {
	srv := testServer(t, Options{Demo: true})

	if w := postForm(t, srv, "/actions/theme", "theme=Nord"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Theme: Nord") {
		t.Fatalf("select Nord: %d %s", w.Code, w.Body.String())
	}
	if w := postForm(t, srv, "/actions/theme", ""); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "Theme: Nord") {
		t.Fatalf("cycle forward stayed on Nord: %d", w.Code)
	}
	if w := postForm(t, srv, "/actions/theme", "direction=backward"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Theme: Nord") {
		t.Fatalf("cycle backward did not return to Nord: %d", w.Code)
	}
}

func TestEnvelopeIncludesAvailableThemes(t *testing.T) {
	srv := testServer(t, Options{Demo: true})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/snapshots", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var env Envelope
	if err := json.NewDecoder(w.Body).Decode(&env); err != nil {
		t.Fatal(err)
	}
	if len(env.AvailableThemes) < 10 {
		t.Fatalf("available_themes count = %d, want at least 10", len(env.AvailableThemes))
	}
}

func TestNoDataReportsErrorMessageAndNoFakeData(t *testing.T) {
	srv := testServer(t, Options{
		Demo: false,
		Collect: func() (Envelope, error) {
			return Envelope{Source: "direct", Snapshots: []core.UsageSnapshot{}}, nil
		},
	})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/snapshots", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var env Envelope
	if err := json.NewDecoder(w.Body).Decode(&env); err != nil {
		t.Fatal(err)
	}
	if len(env.Snapshots) != 0 || len(env.Views) != 0 {
		t.Fatalf("expected empty snapshots/views, got %d/%d", len(env.Snapshots), len(env.Views))
	}
	if !strings.Contains(strings.ToLower(env.Error), "no usage snapshots") {
		t.Fatalf("expected descriptive error message, got %q", env.Error)
	}
}

func TestEmptyStateNoFakeDataOrDemoSuggestionContract(t *testing.T) {
	srv := testServer(t, Options{Demo: true})
	w := getHTML(t, srv, "/")
	if w.Code != http.StatusOK {
		t.Fatalf("/ status = %d, want 200", w.Code)
	}
	body := w.Body.String()
	if strings.Contains(body, "agentusage serve --demo") {
		t.Error("shell should not suggest running agentusage serve --demo")
	}
	if !strings.Contains(body, `id="empty-error"`) {
		t.Error("shell missing #empty-error container")
	}
}

func TestSnapshotsWrongMethodAndRefreshParam(t *testing.T) {
	srv := testServer(t, Options{Demo: true})
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/snapshots", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/v1/snapshots = %d, want 405", w.Code)
	}

	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/snapshots?refresh=1&account_id=test-acc", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET refresh status = %d", w.Code)
	}
}

func TestBasePathServesUnderPrefix(t *testing.T) {
	srv := testServer(t, Options{Demo: true, BasePath: "/agentusage"})
	handler := srv.Handler()

	rootW := httptest.NewRecorder()
	handler.ServeHTTP(rootW, httptest.NewRequest(http.MethodGet, "/", nil))
	if rootW.Code != http.StatusNotFound {
		t.Fatalf("GET / status = %d, want 404 when base path is set", rootW.Code)
	}

	redirW := httptest.NewRecorder()
	handler.ServeHTTP(redirW, httptest.NewRequest(http.MethodGet, "/agentusage", nil))
	if redirW.Code/100 != 3 || redirW.Header().Get("Location") != "/agentusage/" {
		t.Fatalf("GET /agentusage = %d loc=%q", redirW.Code, redirW.Header().Get("Location"))
	}

	for _, path := range []string{
		"/agentusage/",
		"/agentusage/healthz",
		"/agentusage/app.js",
		"/agentusage/app.css",
		"/agentusage/htmx.min.js",
		"/agentusage/partial/app",
		"/agentusage/api/v1/snapshots",
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Errorf("%s status = %d, want 200", path, w.Code)
		}
	}

	idxW := httptest.NewRecorder()
	handler.ServeHTTP(idxW, httptest.NewRequest(http.MethodGet, "/agentusage/", nil))
	html := idxW.Body.String()
	if strings.Contains(html, `href="/app.css"`) || strings.Contains(html, `src="/app.js"`) || strings.Contains(html, `src="/htmx.min.js"`) {
		t.Error("shell must not use root-absolute asset URLs")
	}
	if !strings.Contains(html, `href="app.css"`) || !strings.Contains(html, `src="app.js"`) || !strings.Contains(html, `src="htmx.min.js"`) {
		t.Error("shell should load app.css, app.js and htmx.min.js with relative URLs")
	}
	if !strings.Contains(html, `hx-get="partial/app"`) {
		t.Error("shell should request the app fragment with a relative URL")
	}

	jsW := httptest.NewRecorder()
	handler.ServeHTTP(jsW, httptest.NewRequest(http.MethodGet, "/agentusage/app.js", nil))
	js := jsW.Body.String()
	if strings.Contains(js, `"/api/v1/`) || strings.Contains(js, `"/partial/`) {
		t.Error("app.js must not use root-absolute API/fragment URLs")
	}
	if !strings.Contains(js, `htmx.ajax("GET", "partial/app"`) {
		t.Error("app.js should request the app fragment with a relative URL")
	}
}

func TestNewServerRejectsInvalidBasePath(t *testing.T) {
	if _, err := NewServer(Options{Demo: true, ListenAddr: "127.0.0.1:0", BasePath: "/../secret"}); err == nil {
		t.Fatal("expected invalid base path to fail")
	}
}

func f64(v float64) *float64 { return &v }

func TestIsLoopbackAddr(t *testing.T) {
	cases := []struct {
		addr string
		want bool
	}{
		{"127.0.0.1:8080", true},
		{"localhost:8080", true},
		{"[::1]:8080", true},
		{":8080", false},
		{"0.0.0.0:8080", false},
		{"10.0.0.5:8080", false},
		{"hub.example.com:8080", false},
		{"", false},
		{"127.0.0.1", true},
		{"localhost", true},
	}
	for _, tc := range cases {
		if got := isLoopbackAddr(tc.addr); got != tc.want {
			t.Errorf("isLoopbackAddr(%q) = %v, want %v", tc.addr, got, tc.want)
		}
	}
}

func TestValidateExposure(t *testing.T) {
	cases := []struct {
		name        string
		addr        string
		authToken   string
		allowPublic bool
		wantErr     bool
	}{
		{"loopback v4 + no auth", "127.0.0.1:8080", "", false, false},
		{"loopback localhost + no auth", "localhost:8080", "", false, false},
		{"loopback v6 + no auth", "[::1]:8080", "", false, false},
		{"port-only + no auth", ":8080", "", false, true},
		{"wildcard + no auth", "0.0.0.0:8080", "", false, true},
		{"lan ip + no auth", "10.0.0.5:8080", "", false, true},
		{"hostname + no auth", "serve.example.com:8080", "", false, true},
		{"wildcard + auth", ":8080", "secret", false, false},
		{"wildcard + allow-public", ":8080", "", true, false},
		{"loopback + allow-public", "127.0.0.1:8080", "", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateExposure(tc.addr, tc.authToken, tc.allowPublic)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for addr=%q", tc.addr)
				}
				if !strings.Contains(err.Error(), "AGENTUSAGE_SERVE_TOKEN") || !strings.Contains(err.Error(), "--allow-public") {
					t.Errorf("unexpected error: %v", err)
				}
				return
			}
			if err != nil {
				t.Errorf("expected no error, got: %v", err)
			}
		})
	}
}

func TestNormalizeListenAddr(t *testing.T) {
	if got := normalizeListenAddr(""); got != defaultListenAddr {
		t.Errorf("empty = %q, want %q", got, defaultListenAddr)
	}
	if got := normalizeListenAddr("  :9090  "); got != ":9090" {
		t.Errorf("trimmed = %q, want :9090", got)
	}
}

func TestNormalizeBasePath(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"", "", false},
		{"/", "", false},
		{"/agentusage", "/agentusage", false},
		{"/agentusage/", "/agentusage", false},
		{"agentusage", "/agentusage", false},
		{"  /agentusage  ", "/agentusage", false},
		{"/app3", "/app3", false},
		{"..", "", true},
		{"/../secret", "", true},
		{"//agentusage", "", true},
		{"/agent usage", "", true},
		{"/agentusage/extra", "", true},
	}
	for _, tc := range cases {
		got, err := normalizeBasePath(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("normalizeBasePath(%q) err=%v wantErr=%v", tc.in, err, tc.wantErr)
		} else if !tc.wantErr && got != tc.want {
			t.Errorf("normalizeBasePath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
