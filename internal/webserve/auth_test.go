package webserve

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

// signInServer serves a fake home with one box per provider, whose CLIs are
// shell scripts: agy and codex from bin, cursor-agent from its install folder.
func signInServer(t *testing.T, agy, codex, cursor string) (*Server, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("PATH", filepath.Join(home, "bin")+":/usr/bin:/bin")
	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", filepath.Join(home, "bin"))
	for path, body := range map[string]string{
		"bin/agy":   agy,
		"bin/codex": codex,
		".local/share/cursor-agent/versions/2026.01.01-a/cursor-agent": "exit 9",
		".local/share/cursor-agent/versions/2026.02.01-b/cursor-agent": cursor,
		".agy-containers/work/.gemini/antigravity-cli/token":           "old",
		".codex-containers/work/.codex/auth.json":                      "old",
		".agent-containers/work/.cursor/cli-config.json":               "{}",
	} {
		full := filepath.Join(home, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(path, "bin/") || strings.HasSuffix(path, "/cursor-agent") {
			_ = os.WriteFile(full, []byte("#!/bin/sh\n"+body+"\n"), 0o755)
		}
	}
	cfg := config.DefaultConfig()
	cfg.AutoDetect = true
	s := testServer(t, Options{Config: &cfg, Collect: func() (Envelope, error) { return Envelope{}, nil }})
	t.Cleanup(func() {
		for _, login := range s.logins {
			if login.cancel != nil {
				login.cancel()
				<-login.done
			}
		}
	})
	return s, home
}

func wantReply(t *testing.T, s *Server, path, body string, status int, want string) {
	t.Helper()
	w := postForm(t, s, "/actions/auth/"+path, body)
	if w.Code != status || !strings.Contains(w.Body.String(), want) {
		t.Errorf("%s %s: got %d %s, want %d %q", path, body, w.Code, w.Body.String(), status, want)
	}
}

func readFile(t *testing.T, elem ...string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(elem...))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

const fakeAgy = `echo "Open: https://accounts.google.com/o/oauth2/auth?state=x"
read code
case "$code" in
good) printf 'Select a plan:\n  1. pro\nEnter plan number (1-1, or q to cancel): '; read plan ;;
two) printf 'Select a plan:\n  1. pro\n  2. work\nEnter plan number (1-2, or q to cancel): '; read plan ;;
*) echo "Error: token exchange failed"; exit 1 ;;
esac
echo "new $plan" > "$HOME/.gemini/antigravity-cli/token"`

func TestReauthPastedCode(t *testing.T) {
	s, home := signInServer(t, fakeAgy, "", "")
	box := filepath.Join(home, ".agy-containers/work/.gemini/antigravity-cli")
	const account = "account_id=antigravity-work"

	wantReply(t, s, "start", account, http.StatusOK, `"paste":true`)
	wantReply(t, s, "finish", account+"&code=bad", http.StatusBadGateway, "token exchange failed")
	if got := readFile(t, box, "token"); got != "old" {
		t.Errorf("token after a wrong code = %q", got)
	}
	wantReply(t, s, "start", account, http.StatusOK, "https://accounts.google.com/o/oauth2/auth?state=x")
	replaced := s.logins["antigravity-work"]
	wantReply(t, s, "start", account, http.StatusOK, "accounts.google.com")
	select {
	case <-replaced.done:
	default:
		t.Error("starting again left the earlier CLI running")
	}
	wantReply(t, s, "finish", account+"&code=good%0Aextra", http.StatusBadRequest, "single line")
	wantReply(t, s, "finish", account+"&code=good", http.StatusOK, "signed_in")
	if got := readFile(t, box, "token"); got != "new 1" {
		t.Errorf("token = %q, want the only plan picked", got)
	}

	wantReply(t, s, "start", account, http.StatusOK, `"paste":true`)
	wantReply(t, s, "finish", account+"&code=two", http.StatusOK, `"plans":["pro","work"]`)
	wantReply(t, s, "finish", account+"&code=2", http.StatusOK, "signed_in")
	if got := readFile(t, box, "token"); got != "new 2" {
		t.Errorf("token = %q, want the chosen plan", got)
	}
}

func TestReauthCodexKeepsOldLoginUntilSuccess(t *testing.T) {
	const codex = `printf 'open \033[94mhttps://auth.openai.com/codex/device\033[0m\n   \033[94mABCD-12345\033[0m\n'
while [ ! -e "$HOME/approve" ]; do sleep 0.02; done
[ "$(cat "$HOME/approve")" = yes ] || { echo denied; exit 1; }
echo new > "$CODEX_HOME/auth.json"`
	s, home := signInServer(t, "", codex, "")
	dir := filepath.Join(home, ".codex-containers/work/.codex")
	for _, tc := range []struct {
		approve, want, auth string
		status              int
	}{
		{"no", "denied", "old", http.StatusBadGateway},
		{"yes", "signed_in", "new", http.StatusOK},
	} {
		_ = os.Remove(filepath.Join(home, "approve"))
		wantReply(t, s, "start", "account_id=codex-work", http.StatusOK, `"code":"ABCD-12345"`)
		if got := readFile(t, dir, "auth.json"); got != "old" {
			t.Errorf("auth.json during sign-in = %q", got)
		}
		if err := os.WriteFile(filepath.Join(home, "approve"), []byte(tc.approve), 0o600); err != nil {
			t.Fatal(err)
		}
		wantReply(t, s, "finish", "account_id=codex-work", tc.status, tc.want)
		if got := readFile(t, dir, "auth.json"); got != tc.auth {
			t.Errorf("auth.json after %q = %q, want %q", tc.approve, got, tc.auth)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".reauth-*")); len(left) > 0 {
		t.Errorf("scratch folders left behind: %v", left)
	}
}

func TestReauthCursorUsesNewestInstallAndBoxHome(t *testing.T) {
	s, home := signInServer(t, "", "", `echo "link: https://cursor.com/loginDeepControl?uuid=1"; echo done > "$HOME/.cursor/signed-in"`)
	wantReply(t, s, "start", "account_id=cursor-work", http.StatusOK, "https://cursor.com/loginDeepControl?uuid=1")
	wantReply(t, s, "finish", "account_id=cursor-work", http.StatusOK, "signed_in")
	readFile(t, home, ".agent-containers/work/.cursor/signed-in")
}

func TestReauthRejects(t *testing.T) {
	s, home := signInServer(t, `echo "https://evil.example/login"; echo nope`, "", "")
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "bin/claude"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	wantReply(t, s, "start", "account_id=antigravity-work", http.StatusBadGateway, "without a link")
	wantReply(t, s, "start", "account_id=nope", http.StatusBadRequest, "no browser sign-in")
	wantReply(t, s, "finish", "account_id=codex-work&code=x", http.StatusBadRequest, "expired")
	wantReply(t, s, "key", "account_id=nope&key=k", http.StatusBadRequest, "does not take an API key")
	wantReply(t, s, "start", "account_id=claude-code", http.StatusOK, "https://claude.ai/oauth/authorize")
	wantReply(t, s, "finish", "account_id=claude-code&code=", http.StatusBadRequest, "paste the code")
	if w := getHTML(t, s, "/actions/auth/start"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET start: got %d", w.Code)
	}
	wantReply(t, testServer(t, Options{Demo: true}), "start", "account_id=codex-cli", http.StatusBadRequest, "demo mode")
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
