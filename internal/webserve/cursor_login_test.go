package webserve

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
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

func TestCursorLoginURLParsesThroughANSI(t *testing.T) {
	line := "\x1b[2mOpen a browser and navigate to this link: \x1b[36mhttps://cursor.com/loginDeepControl?challenge=abc&uuid=1&mode=login\x1b[0m"
	got := cursorLoginURLRe.FindString(ansiRe.ReplaceAllString(line, ""))
	if got != "https://cursor.com/loginDeepControl?challenge=abc&uuid=1&mode=login" {
		t.Fatalf("got %q", got)
	}
}
