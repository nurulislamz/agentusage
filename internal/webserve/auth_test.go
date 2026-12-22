package webserve

import (
	"net/http"
	"strings"
	"testing"

	"github.com/nurulislamz/agentusage/internal/core"
)

func TestClaudeAuthStartReturnsAuthorizeURL(t *testing.T) {
	s := testServer(t, Options{Demo: true})
	w := postForm(t, s, "/actions/auth/claude/start", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "https://claude.ai/oauth/authorize") {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
	if s.claudeLogin == nil {
		t.Fatal("expected pending login after start")
	}
}

func TestAuthActionsReject(t *testing.T) {
	s := testServer(t, Options{Demo: true})
	for _, tc := range []struct{ name, path, body, want string }{
		{"empty code", "claude/complete", "code=", "paste the code"},
		{"no pending login", "claude/complete", "code=abc%23def", "expired"},
		{"key for unknown account", "key", "account_id=nope&key=k", "does not take an API key"},
		{"cursor login for unknown account", "cursor/start", "account_id=nope", "not a Cursor account"},
	} {
		w := postForm(t, s, "/actions/auth/"+tc.path, tc.body)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("%s: got %d %s", tc.name, w.Code, w.Body.String())
		}
	}
	if w := getHTML(t, s, "/actions/auth/claude/start"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET start: got %d", w.Code)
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

func TestCursorLoginURLParsesThroughANSI(t *testing.T) {
	line := "\x1b[2mOpen a browser and navigate to this link: \x1b[36mhttps://cursor.com/loginDeepControl?challenge=abc&uuid=1&mode=login\x1b[0m"
	got := cursorLoginURLRe.FindString(ansiRe.ReplaceAllString(line, ""))
	if got != "https://cursor.com/loginDeepControl?challenge=abc&uuid=1&mode=login" {
		t.Fatalf("got %q", got)
	}
}
