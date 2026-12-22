package webserve

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/nurulislamz/agentusage/internal/core"
)

func TestClaudeAuthStartReturnsAuthorizeURL(t *testing.T) {
	s := &Server{}
	req := httptest.NewRequest(http.MethodPost, "/actions/auth/claude/start", nil)
	w := httptest.NewRecorder()
	s.handleClaudeAuthStart(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "https://claude.ai/oauth/authorize") {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
	if s.claudeLogin.take() == nil {
		t.Fatal("expected pending login after start")
	}
}

func TestClaudeAuthCompleteRejectsMissingOrUnstarted(t *testing.T) {
	s := &Server{}
	post := func(code string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/actions/auth/claude/complete", strings.NewReader(url.Values{"code": {code}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		s.handleClaudeAuthComplete(w, req)
		return w
	}
	if w := post(""); w.Code != http.StatusBadRequest {
		t.Fatalf("empty code: %d", w.Code)
	}
	if w := post("abc#def"); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "expired") {
		t.Fatalf("no pending login: %d %s", w.Code, w.Body.String())
	}
}

func TestClaudeAuthRejectsGet(t *testing.T) {
	s := &Server{}
	w := httptest.NewRecorder()
	s.handleClaudeAuthStart(w, httptest.NewRequest(http.MethodGet, "/actions/auth/claude/start", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("got %d", w.Code)
	}
}

func TestAuthKeyRejectsUnknownAccount(t *testing.T) {
	s := &Server{collector: newCollector(Options{Demo: true})}
	req := httptest.NewRequest(http.MethodPost, "/actions/auth/key", strings.NewReader(url.Values{"account_id": {"nope"}, "key": {"k"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	s.handleAuthKey(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}

func TestClaudeSignInNote(t *testing.T) {
	old := hasClaudeSignIn
	defer func() { hasClaudeSignIn = old }()

	live := core.NewUsageSnapshot("claude_code", "acct")
	live.Metrics["usage_five_hour"] = core.Metric{Used: core.Float64Ptr(10)}
	dead := core.NewUsageSnapshot("claude_code", "acct")

	for _, tc := range []struct {
		name   string
		snap   core.UsageSnapshot
		signed bool
		want   string
	}{
		{"live with own sign-in", live, true, ""},
		{"live on borrowed login", live, false, "Claude Code's login"},
		{"quota unavailable", dead, true, "quota unavailable"},
	} {
		hasClaudeSignIn = func() bool { return tc.signed }
		got := claudeSignInNote(Envelope{Snapshots: []core.UsageSnapshot{tc.snap}})
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: note = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestCursorAuthStartRejectsNonCursorAccount(t *testing.T) {
	s := &Server{collector: newCollector(Options{Demo: true})}
	req := httptest.NewRequest(http.MethodPost, "/actions/auth/cursor/start", strings.NewReader(url.Values{"account_id": {"nope"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	s.handleCursorAuthStart(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}

func TestCursorLoginURLParsesThroughANSI(t *testing.T) {
	line := "\x1b[2mOpen a browser and navigate to this link: \x1b[36mhttps://cursor.com/loginDeepControl?challenge=abc&uuid=1&mode=login\x1b[0m"
	got := cursorLoginURLRe.FindString(ansiRe.ReplaceAllString(line, ""))
	if got != "https://cursor.com/loginDeepControl?challenge=abc&uuid=1&mode=login" {
		t.Fatalf("got %q", got)
	}
}
