package webserve

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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

func TestAppFragmentShowsRosterAndSelectedAccount(t *testing.T) {
	srv := testServer(t, Options{Demo: true})
	w := getHTML(t, srv, "/partial/app?account=claude-code")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	mustContain(t, body,
		`class="roster"`,
		`<h1>claude-code</h1>`,
		"Usage 5h", "62% left", // quota gauge from the view model
		"theme-vars", // theme palette pushed out-of-band
	)
	if strings.Count(body, ` selected"`) < 1 || strings.Count(body, `class="item ok selected"`)+strings.Count(body, `class="item warn selected"`)+strings.Count(body, `class="item crit selected"`)+strings.Count(body, `class="item dim selected"`) != 1 {
		t.Errorf("want exactly one selected roster item")
	}
}

func TestAppFragmentKeyboardNavigationMovesSelection(t *testing.T) {
	srv := testServer(t, Options{Demo: true})
	first := getHTML(t, srv, "/partial/app").Body.String()
	next := getHTML(t, srv, "/partial/app?dir=next").Body.String()
	h1 := func(s string) string {
		i := strings.Index(s, "<h1>")
		j := strings.Index(s, "</h1>")
		if i < 0 || j < i {
			return ""
		}
		return s[i+4 : j]
	}
	if h1(first) == "" || h1(first) == h1(next) {
		t.Fatalf("dir=next did not move selection: %q -> %q", h1(first), h1(next))
	}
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
	mustContain(t, before, "62% left")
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

func TestEveryLayoutRenders(t *testing.T) {
	srv := testServer(t, Options{Demo: true})
	marks := map[string]string{
		"split":  `class="roster"`,
		"matrix": `class="matrix-table"`,
		"bento":  `class="bento-tiles-grid"`,
		"bars":   `class="board-grid board-bars"`,
		"dials":  `class="dial-svg"`,
		"strips": `class="strip-gauges"`,
	}
	for _, l := range layoutList {
		w := getHTML(t, srv, "/partial/app?layout="+l.ID)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", l.ID, w.Code, w.Body.String())
		}
		body := w.Body.String()
		mustContain(t, body, `data-layout="`+l.ID+`"`, marks[l.ID])
		if !strings.Contains(w.Header().Get("Set-Cookie"), cookieLayout+"="+l.ID) {
			t.Errorf("%s: layout cookie not set: %q", l.ID, w.Header().Values("Set-Cookie"))
		}
	}
}

func TestLayoutActionCycles(t *testing.T) {
	srv := testServer(t, Options{Demo: true})
	w := postForm(t, srv, "/actions/layout", "layout=next")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	mustContain(t, w.Body.String(), `data-layout="matrix"`)
	if got := cycleLayout("split", -1); got != "strips" {
		t.Errorf("prev from split = %q, want strips", got)
	}
	if got := layoutFor("nope").ID; got != "split" {
		t.Errorf("unknown layout = %q, want split", got)
	}
}

func TestInspectRendersAccountDetail(t *testing.T) {
	srv := testServer(t, Options{Demo: true})
	w := getHTML(t, srv, "/inspect?account=claude-code")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	mustContain(t, w.Body.String(), "<h1>claude-code</h1>", "Usage 5h")
	mustContain(t, getHTML(t, srv, "/inspect?account=cursor-ide").Body.String(), "<h1>cursor-ide</h1>", "Spending")
	if w := getHTML(t, srv, "/inspect?account=missing"); w.Code != http.StatusNotFound {
		t.Errorf("missing account status = %d, want 404", w.Code)
	}
}

func TestBandPillAndTitle(t *testing.T) {
	cases := []struct {
		g           view.Gauge
		pill, title string
	}{
		{view.Gauge{Label: "Gemini (5h Limit)", Window: "5h"}, "5h", "Gemini"},
		{view.Gauge{Label: "Claude/Opus (Weekly)", Window: "7d"}, "7d", "Claude/Opus"},
		{view.Gauge{Label: "Weekly Quota"}, "7d", "Quota"},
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
