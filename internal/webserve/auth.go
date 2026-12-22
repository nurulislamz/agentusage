package webserve

import (
	"bufio"
	"context"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/detect"
	"github.com/nurulislamz/agentusage/internal/providers"
	"github.com/nurulislamz/agentusage/internal/providers/claude_code"
	"github.com/nurulislamz/agentusage/internal/providers/cursor"
)

const (
	// claudeLoginTTL bounds how long a started sign-in stays redeemable.
	claudeLoginTTL = 15 * time.Minute
	// cursorLoginURLWait bounds how long we wait for the CLI to print its link.
	cursorLoginURLWait = 30 * time.Second
	// cursorLoginTTL bounds how long the CLI keeps polling for approval.
	cursorLoginTTL = 10 * time.Minute
)

// hasClaudeSignIn is a variable so tests don't read the real credentials.
var hasClaudeSignIn = claude_code.HasAgentSignIn

// claudeSignInNote says why to sign in to Claude, or "" when there's no need.
func claudeSignInNote(env Envelope) string {
	for _, snap := range env.Snapshots {
		if _, live := snap.Metrics["usage_five_hour"]; live && snap.ProviderID == "claude_code" && !strings.Contains(snap.Message, "login claude") {
			if hasClaudeSignIn() {
				return ""
			}
			return "Using Claude Code's login, which stops updating when it expires"
		}
	}
	return "Live 5h/7d quota unavailable — sign in to Claude"
}

// apiKeyProviders returns provider IDs that authenticate with a pasted API key.
func apiKeyProviders() map[string]bool {
	out := make(map[string]bool)
	for _, p := range providers.AllProviders() {
		out[p.ID()] = p.Spec().Auth.Type == core.ProviderAuthTypeAPIKey
	}
	return out
}

// handleAuthKey stores a pasted API key for an account the panel lists. The
// key is written to credentials.json (0600) and never echoed back.
func (s *Server) handleAuthKey(w http.ResponseWriter, r *http.Request) error {
	id, key := param(r, "account_id"), strings.TrimSpace(r.PostFormValue("key"))
	if id == "" || key == "" {
		return badRequest("account and key are required")
	}
	if !apiKeyProviders()[s.panelProviders(s.envelopeOrError())[id]] {
		return badRequest("account does not take an API key")
	}
	if err := config.SaveCredential(id, key); err != nil {
		return err
	}
	return writeJSON(w, map[string]string{"status": "saved"})
}

// handleClaudeAuthStart begins a Claude sign-in and returns the URL to open.
// The PKCE verifier stays here; a second start replaces the first.
func (s *Server) handleClaudeAuthStart(w http.ResponseWriter, _ *http.Request) error {
	login := claude_code.NewClaudeLogin()
	s.mu.Lock()
	s.claudeLogin, s.claudeStarted = login, time.Now()
	s.mu.Unlock()
	return writeJSON(w, map[string]string{"url": login.AuthorizeURL})
}

// handleClaudeAuthComplete redeems the code the user pasted from Anthropic's
// callback page and stores the resulting sign-in.
func (s *Server) handleClaudeAuthComplete(w http.ResponseWriter, r *http.Request) error {
	code := strings.TrimSpace(r.PostFormValue("code"))
	if code == "" {
		return badRequest("paste the code shown after approving")
	}
	s.mu.Lock()
	login, started := s.claudeLogin, s.claudeStarted
	s.mu.Unlock()
	if login == nil || time.Since(started) > claudeLoginTTL {
		return badRequest("sign-in expired — click Sign in again")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if _, err := login.Complete(ctx, code); err != nil {
		return statusError{http.StatusBadGateway, err.Error()}
	}
	s.mu.Lock()
	s.claudeLogin = nil
	s.mu.Unlock()
	return writeJSON(w, map[string]string{"status": "signed_in"})
}

var (
	cursorLoginURLRe = regexp.MustCompile(`https://[^\s"'<>\x1b]+`)
	ansiRe           = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	cursorBoxRe      = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
)

// handleCursorAuthStart runs the account's Cursor login command, returns the
// sign-in link it prints, and leaves the CLI polling until the user approves
// (it stores the new token itself).
func (s *Server) handleCursorAuthStart(w http.ResponseWriter, r *http.Request) error {
	id := param(r, "account_id")
	cfg := s.collector.cfg.Load()
	var args []string
	for _, acct := range core.MergeAccounts(cfg.Accounts, cfg.AutoDetectedAccounts) {
		if acct.ID == id && acct.Provider == "cursor" {
			args = cursor.LoginArgs(acct)
		}
	}
	if args == nil {
		return badRequest("not a Cursor account")
	}
	if args[0] == "agent-box" && !cursorBoxRe.MatchString(args[1]) {
		return badRequest("invalid box name")
	}
	ctx, cancel := context.WithTimeout(context.Background(), cursorLoginTTL)
	cmd := exec.CommandContext(ctx, core.FirstNonEmpty(detect.FindBinary(args[0]), args[0]), args[1:]...)
	cmd.Env = append(os.Environ(), "NO_OPEN_BROWSER=1", "NO_COLOR=1")
	// Own process group, killed as a whole on cancel, so `agent` inside
	// agent-box's bwrap sandbox goes too.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	out, err := cmd.StdoutPipe()
	cmd.Stderr = cmd.Stdout
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		cancel()
		return err
	}
	s.mu.Lock()
	if stop := s.cursorLogins[id]; stop != nil {
		stop() // a second click replaces the first login
	}
	s.cursorLogins[id] = cancel
	s.mu.Unlock()

	links := make(chan string, 1)
	go func() {
		defer cancel()
		// Drain all output so the CLI never blocks on a full pipe.
		for sc := bufio.NewScanner(out); sc.Scan(); {
			if u := cursorLoginURLRe.FindString(ansiRe.ReplaceAllString(sc.Text(), "")); u != "" {
				select {
				case links <- u:
				default:
				}
			}
		}
		_ = cmd.Wait()
	}()

	select {
	case u := <-links:
		return writeJSON(w, map[string]string{"url": u})
	case <-ctx.Done():
		return statusError{http.StatusBadGateway, "login command exited without printing a link"}
	case <-time.After(cursorLoginURLWait):
		cancel()
		return statusError{http.StatusGatewayTimeout, "timed out waiting for the sign-in link"}
	}
}
