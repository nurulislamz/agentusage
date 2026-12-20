package webserve

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers"
	"github.com/nurulislamz/agentusage/internal/providers/claude_code"
)

// claudeLoginTTL bounds how long a started sign-in stays redeemable.
const claudeLoginTTL = 15 * time.Minute

// claudeLoginState holds the one in-flight Claude sign-in (PKCE verifier and
// state live server-side only; the browser just gets the authorize URL).
type claudeLoginState struct {
	mu      sync.Mutex
	login   *claude_code.ClaudeLogin
	started time.Time
}

func (c *claudeLoginState) begin() (string, error) {
	login, err := claude_code.NewClaudeLogin()
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	c.login, c.started = login, time.Now()
	c.mu.Unlock()
	return login.AuthorizeURL, nil
}

func (c *claudeLoginState) take() *claude_code.ClaudeLogin {
	c.mu.Lock()
	defer c.mu.Unlock()
	l := c.login
	if l == nil || time.Since(c.started) > claudeLoginTTL {
		c.login = nil
		return nil
	}
	return l
}

func (c *claudeLoginState) clear() {
	c.mu.Lock()
	c.login = nil
	c.mu.Unlock()
}

// claudeNeedsSignIn reports whether Claude's live 5h quota is unavailable:
// no usage_five_hour metric, or the provider is asking for `login claude`.
// (Raw is stripped before the web layer, so this reads only exported fields.)
func claudeNeedsSignIn(env Envelope) bool {
	for _, snap := range env.Snapshots {
		if snap.ProviderID != "claude_code" {
			continue
		}
		if _, ok := snap.Metrics["usage_five_hour"]; ok && !strings.Contains(snap.Message, "login claude") {
			return false
		}
	}
	return true
}

// hasClaudeSignIn is a variable so tests don't read the real credentials.
var hasClaudeSignIn = claude_code.HasAgentSignIn

// claudeSignInNote says why to sign in to Claude, or "" when there's no need.
func claudeSignInNote(env Envelope) string {
	switch {
	case claudeNeedsSignIn(env):
		return "Live 5h/7d quota unavailable — sign in to Claude"
	case !hasClaudeSignIn():
		return "Using Claude Code's login, which stops updating when it expires"
	}
	return ""
}

// apiKeyProviders returns provider IDs that authenticate with a pasted API key.
func apiKeyProviders() map[string]bool {
	out := make(map[string]bool)
	for _, p := range providers.AllProviders() {
		if p.Spec().Auth.Type == core.ProviderAuthTypeAPIKey {
			out[p.ID()] = true
		}
	}
	return out
}

// handleAuthKey stores a pasted API key for an account whose provider uses
// one. The key is written to credentials.json (0600) and never echoed back.
func (s *Server) handleAuthKey(w http.ResponseWriter, r *http.Request) {
	if !s.requireUIAction(w, r) {
		return
	}
	_ = r.ParseForm()
	accountID := strings.TrimSpace(r.PostFormValue("account_id"))
	key := strings.TrimSpace(r.PostFormValue("key"))
	if accountID == "" || key == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "account and key are required"})
		return
	}
	// Only accounts the panel already lists, and only API-key providers.
	ok := false
	env := s.envelopeOrError()
	keyed := apiKeyProviders()
	for _, g := range s.providerPanelGroups(env) {
		for _, row := range g.Rows {
			if row.AccountID == accountID && keyed[row.ProviderID] {
				ok = true
			}
		}
	}
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "account does not take an API key"})
		return
	}
	if err := config.SaveCredential(accountID, key); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "saved"})
}

// handleClaudeAuthStart begins a Claude sign-in and returns the URL the
// browser should open.
func (s *Server) handleClaudeAuthStart(w http.ResponseWriter, r *http.Request) {
	if !s.requireUIAction(w, r) {
		return
	}
	url, err := s.claudeLogin.begin()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": url})
}

// handleClaudeAuthComplete redeems the code the user pasted from Anthropic's
// callback page and stores the resulting sign-in.
func (s *Server) handleClaudeAuthComplete(w http.ResponseWriter, r *http.Request) {
	if !s.requireUIAction(w, r) {
		return
	}
	_ = r.ParseForm()
	code := strings.TrimSpace(r.PostFormValue("code"))
	if code == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "paste the code shown after approving"})
		return
	}
	login := s.claudeLogin.take()
	if login == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "sign-in expired — click Sign in again"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if _, err := login.Complete(ctx, code); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	s.claudeLogin.clear()
	writeJSON(w, http.StatusOK, map[string]string{"status": "signed_in"})
}
