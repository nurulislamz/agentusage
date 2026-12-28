package webserve

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/view"
)

func getHTML(t *testing.T, srv *Server, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	return w
}

func postForm(t *testing.T, srv *Server, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	return w
}

func mustContain(t *testing.T, body string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q", want)
		}
	}
}

func TestShellRenders(t *testing.T) {
	srv := testServer(t, Options{Demo: true})
	w := getHTML(t, srv, "/")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	mustContain(t, w.Body.String(), `hx-get="partial/app"`, "app.css", "htmx.min.js", `id="filter-input"`)
}

func TestAppFragmentFilter(t *testing.T) {
	srv := testServer(t, Options{Demo: true})
	body := getHTML(t, srv, "/partial/app?q=codex").Body.String()
	mustContain(t, body, "has-query")
	if strings.Contains(body, ">claude-code<") {
		t.Errorf("filter should hide non-matching accounts")
	}
	empty := getHTML(t, srv, "/partial/app?q=zzz-no-match").Body.String()
	mustContain(t, empty, "No accounts match")
}

func TestUsageModeActionFlipsGaugeCaptions(t *testing.T) {
	srv := testServer(t, Options{Demo: true})
	before := getHTML(t, srv, "/partial/app?account=claude-code").Body.String()
	mustContain(t, before, "62% left", "Last refresh at", "0 seconds ago")
	w := postForm(t, srv, "/actions/usage-mode", "")
	if w.Code != http.StatusOK {
		t.Fatalf("usage-mode status = %d", w.Code)
	}
	after := getHTML(t, srv, "/partial/app?account=claude-code").Body.String()
	mustContain(t, after, "38% used")
}

func TestSelectIndexWraps(t *testing.T) {
	accounts := []view.Account{{Key: "x:1", AccountID: "1"}, {Key: "x:2", AccountID: "2"}}
	if got := selectIndex(accounts, "2", "next"); got != 0 {
		t.Errorf("next from last = %d, want 0", got)
	}
	if got := selectIndex(accounts, "x:1", "prev"); got != 1 {
		t.Errorf("prev from first = %d, want 1", got)
	}
	if got := selectIndex(nil, "", ""); got != -1 {
		t.Errorf("empty = %d, want -1", got)
	}
}

func TestBandPillAndTitle(t *testing.T) {
	cases := []struct {
		g           view.Gauge
		pill, title string
	}{
		{view.Gauge{Label: "Gemini (5h Limit)", Window: "5h"}, "5h", "Gemini"},
		{view.Gauge{Label: "Claude/Opus (Weekly)", Window: "7d"}, "7d", "Claude/Opus"},
		{view.Gauge{Label: "Weekly Quota", Window: "7d"}, "7d", "Quota"},
		{view.Gauge{Label: "Included"}, "Quota", "Included"},
	}
	for _, c := range cases {
		if got := band(c.g); got != c.pill {
			t.Errorf("band(%q) = %q, want %q", c.g.Label, got, c.pill)
		}
		if got := bandTitle(c.g); got != c.title {
			t.Errorf("bandTitle(%q) = %q, want %q", c.g.Label, got, c.title)
		}
	}
}

func TestPoolsGroupWindowsByName(t *testing.T) {
	got := pools([]view.Gauge{
		{Label: "Gemini (5h Limit)", Window: "5h"},
		{Label: "Gemini (Weekly)", Window: "7d"},
		{Label: "Claude/Opus (5h Limit)", Window: "5h"},
		{Label: "Claude/Opus (Weekly)", Window: "7d"},
		{Label: "Included"},
	})
	var names []string
	for _, p := range got {
		names = append(names, fmt.Sprintf("%s:%d", p.Title, len(p.Gauges)))
	}
	if strings.Join(names, ",") != "Gemini:2,Claude/Opus:2,Included:1" {
		t.Errorf("pools = %v", names)
	}
}

// selectedRow returns the account name in the highlighted row.
func selectedRow(body string) string {
	_, rest, _ := strings.Cut(body, `class="matrix-row selected"`)
	_, rest, _ = strings.Cut(rest, `matrix-app-title">`)
	name, _, _ := strings.Cut(rest, "<")
	return name
}

func TestAppFragmentShowsQuotaMatrix(t *testing.T) {
	srv := testServer(t, Options{Demo: true})
	// Old bookmarks may still carry layout and expand parameters.
	for _, path := range []string{"/partial/app?account=claude-code", "/partial/app?account=claude-code&layout=split&expand=claude_code:claude-code"} {
		w := getHTML(t, srv, path)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status = %d: %s", path, w.Code, w.Body.String())
		}
		body := w.Body.String()
		mustContain(t, body, `class="matrix-table"`, "62% left", "theme-vars", `aria-label="Refresh claude-code"`, `partial/app?refresh=1&amp;focus=claude-code`)
		if got := selectedRow(body); got != "claude-code" || strings.Count(body, `matrix-row selected`) != 1 {
			t.Errorf("%s: selected row = %q", path, got)
		}
		for _, gone := range []string{"matrix-drawer", "Inspect", "Spending", "matrix-toggle", "<polyline", "au_layout"} {
			if strings.Contains(body, gone) {
				t.Errorf("%s: body still has %q", path, gone)
			}
		}
	}
	if w := getHTML(t, srv, "/inspect?account=claude-code"); w.Code != http.StatusNotFound {
		t.Errorf("/inspect status = %d, want 404", w.Code)
	}
}

func TestAppFragmentKeyboardNavigationMovesSelection(t *testing.T) {
	srv := testServer(t, Options{Demo: true})
	first := selectedRow(getHTML(t, srv, "/partial/app").Body.String())
	next := selectedRow(getHTML(t, srv, "/partial/app?dir=next").Body.String())
	if first == "" || next == "" || first == next {
		t.Fatalf("dir=next did not move selection: %q -> %q", first, next)
	}
}

func TestRowShowsErrorOnlyWhenNeeded(t *testing.T) {
	srv := testServer(t, Options{Collect: func() (Envelope, error) {
		bad := core.NewUsageSnapshot("codex", "bad-box")
		bad.Status, bad.Message = core.StatusError, "token <expired>"
		ok := core.NewUsageSnapshot("codex", "ok-box")
		ok.Status, ok.Message = core.StatusOK, "chatty but fine"
		return Envelope{Snapshots: []core.UsageSnapshot{bad, ok}}, nil
	}})
	body := getHTML(t, srv, "/partial/app").Body.String()
	mustContain(t, body, `<div class="matrix-error">token &lt;expired&gt;</div>`)
	if strings.Contains(body, "chatty but fine") {
		t.Error("healthy account shows a message")
	}
}

// Hidden accounts aren't collected, so Show must fetch the account itself
// rather than redraw from a cache that can't contain it.
func TestShowFetchesHiddenAccountImmediately(t *testing.T) {
	for _, tc := range []struct {
		name     string
		fetchErr error
	}{{"fetched", nil}, {"fetch fails", errors.New("daemon offline")}} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.Dashboard.Providers = []config.DashboardProviderConfig{{AccountID: "box-a", Enabled: true}, {AccountID: "box-b", Enabled: false}}
			srv := testServer(t, Options{Demo: true, Config: &cfg})
			srv.collector.snapshotFetch = func(_ context.Context, refresh bool, accountID string) ([]core.UsageSnapshot, string, error) {
				a := core.NewUsageSnapshot("antigravity", "box-a")
				a.Status = core.StatusOK
				if !refresh {
					return []core.UsageSnapshot{a}, "stub", nil
				}
				if accountID != "box-b" {
					t.Errorf("refreshed %q, want box-b", accountID)
				}
				b := core.NewUsageSnapshot("antigravity", "box-b")
				b.Status = core.StatusOK
				return []core.UsageSnapshot{a, b}, "stub", tc.fetchErr
			}
			if body := getHTML(t, srv, "/partial/app").Body.String(); strings.Contains(body, ">box-b<") {
				t.Fatal("box-b should start hidden")
			}
			w := postForm(t, srv, "/actions/providers", "op=show&account_id=box-b")
			if w.Code != http.StatusOK {
				t.Fatalf("show status = %d", w.Code)
			}
			app, _, _ := strings.Cut(w.Body.String(), `id="providers-content"`)
			waiting := strings.Contains(app, "waiting for its first update")
			if tc.fetchErr == nil && (!strings.Contains(app, `matrix-app-title">box-b<`) || waiting) {
				t.Error("box-b missing from the dashboard right after Show")
			}
			if tc.fetchErr != nil && (!waiting || !strings.Contains(app, "box-a")) {
				t.Error("failed fetch should keep the other accounts and say it is waiting")
			}
		})
	}
}

func TestAccountRefreshPollsOneAccount(t *testing.T) {
	srv := testServer(t, Options{Demo: true})
	var gotRefresh bool
	var gotID string
	srv.collector.snapshotFetch = func(_ context.Context, refresh bool, accountID string) ([]core.UsageSnapshot, string, error) {
		gotRefresh, gotID = refresh, accountID
		snap := core.NewUsageSnapshot("cursor", "cursor-physics")
		snap.Status = core.StatusOK
		return []core.UsageSnapshot{snap}, "stub", nil
	}
	w := getHTML(t, srv, "/partial/app?refresh=1&focus=cursor-physics&account=cursor-physics")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	if !gotRefresh || gotID != "cursor-physics" {
		t.Fatalf("refresh=%v account=%q, want refresh of cursor-physics", gotRefresh, gotID)
	}
	mustContain(t, w.Body.String(), "Refreshed cursor-physics", `aria-label="Refresh cursor-physics"`)
}
