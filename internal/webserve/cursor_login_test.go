package webserve

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

func TestCursorAuthStartRejectsNonCursorAccount(t *testing.T) {
	s := &Server{collector: newCollector(Options{})}
	req := httptest.NewRequest(http.MethodPost, "/actions/auth/cursor/start", strings.NewReader(url.Values{"account_id": {"nope"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	s.handleCursorAuthStart(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}

func TestCursorAuthStartRejectsReservedBoxNames(t *testing.T) {
	// Sign in on cursor-rm must not exec `agent-box rm login` (deletes box "login").
	cfg := config.DefaultConfig()
	for _, id := range []string{"cursor-rm", "cursor-delete", "cursor-remove", "cursor-.."} {
		cfg.AutoDetectedAccounts = append(cfg.AutoDetectedAccounts, core.AccountConfig{
			ID:       id,
			Provider: "cursor",
		})
	}
	s := &Server{collector: newCollector(Options{Config: &cfg})}
	for _, id := range []string{"cursor-rm", "cursor-delete", "cursor-remove", "cursor-.."} {
		req := httptest.NewRequest(http.MethodPost, "/actions/auth/cursor/start", strings.NewReader(url.Values{"account_id": {id}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		s.handleCursorAuthStart(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: got %d %s, want 400 before exec", id, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "not found") {
			t.Fatalf("%s: reached binary lookup; reserved name must be rejected first: %s", id, w.Body.String())
		}
	}
}

func TestCursorLoginURLParsesThroughANSI(t *testing.T) {
	line := "\x1b[2mOpen a browser and navigate to this link: \x1b[36mhttps://cursor.com/loginDeepControl?challenge=abc&uuid=1&mode=login\x1b[0m"
	got := cursorLoginURLRe.FindString(ansiRe.ReplaceAllString(line, ""))
	if got != "https://cursor.com/loginDeepControl?challenge=abc&uuid=1&mode=login" {
		t.Fatalf("got %q", got)
	}
}
