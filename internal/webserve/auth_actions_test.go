package webserve

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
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
	s := &Server{collector: newCollector(Options{})}
	req := httptest.NewRequest(http.MethodPost, "/actions/auth/key", strings.NewReader(url.Values{"account_id": {"nope"}, "key": {"k"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	s.handleAuthKey(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}
