package claude_code

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/flock"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

// agentusage's own Claude sign-in. Borrowing the Claude Code CLI's token from
// ~/.claude/.credentials.json only works while Claude Code keeps refreshing it,
// and refreshing it ourselves would rotate Claude Code's single-use refresh
// token out from under it. So `agentusage login claude` runs its own OAuth
// (PKCE) sign-in with the public Claude Code client ID, asks only for the
// user:profile scope the usage endpoint needs, and keeps the token pair in
// agentusage's credentials.json where it can be renewed independently.

const (
	// AgentOAuthAccountID keys the sign-in in credentials.json.
	AgentOAuthAccountID = "claude-code"

	claudeOAuthClientID    = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
	claudeOAuthScope       = "user:profile"
	claudeOAuthRedirectURI = "https://platform.claude.com/oauth/code/callback"

	// agentOAuthRefreshMargin renews the access token this long before it
	// expires, so a poll never sends a token that dies mid-request.
	agentOAuthRefreshMargin = 5 * time.Minute
)

// Package variables rather than constants so tests can point them at an
// httptest server and a temp credentials file.
var (
	claudeOAuthAuthorizeURL = "https://claude.ai/oauth/authorize"
	claudeOAuthTokenURL     = "https://platform.claude.com/v1/oauth/token"
	agentOAuthCredsPath     = config.CredentialsPath
)

// ErrAgentOAuthNotSignedIn means no agentusage Claude sign-in is stored.
var ErrAgentOAuthNotSignedIn = errors.New("not signed in (run `agentusage login claude`)")

// ErrAgentOAuthSignInExpired means Anthropic refused the stored refresh token;
// only a new `agentusage login claude` can recover.
var ErrAgentOAuthSignInExpired = errors.New("Claude sign-in expired (run `agentusage login claude`)")

// ClaudeLogin is one in-progress sign-in: the URL to open and the PKCE
// verifier/state needed to redeem the code the user pastes back.
type ClaudeLogin struct {
	AuthorizeURL string
	state        string
	verifier     string
}

// NewClaudeLogin starts a sign-in with a fresh PKCE pair and state.
func NewClaudeLogin() *ClaudeLogin {
	// PKCE wants a verifier of 43-128 characters; one rand.Text is 26.
	l := &ClaudeLogin{state: rand.Text(), verifier: rand.Text() + rand.Text()}
	sum := sha256.Sum256([]byte(l.verifier))
	l.AuthorizeURL = claudeOAuthAuthorizeURL + "?" + url.Values{
		"code":                  {"true"},
		"client_id":             {claudeOAuthClientID},
		"response_type":         {"code"},
		"redirect_uri":          {claudeOAuthRedirectURI},
		"scope":                 {claudeOAuthScope},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
		"state":                 {l.state},
	}.Encode()
	return l
}

// Complete redeems the pasted authorization code and stores the resulting
// token pair. The callback page shows the code as "code#state"; a bare code or
// the full callback URL is accepted too.
func (l *ClaudeLogin) Complete(ctx context.Context, pasted string) (config.OAuthToken, error) {
	code, state, err := parsePastedAuthCode(pasted)
	if err != nil {
		return config.OAuthToken{}, err
	}
	if state != "" && state != l.state {
		return config.OAuthToken{}, fmt.Errorf("claude_code: state mismatch; start the sign-in again")
	}
	token, err := postClaudeToken(ctx, map[string]string{
		"grant_type":    "authorization_code",
		"client_id":     claudeOAuthClientID,
		"code":          code,
		"state":         l.state,
		"redirect_uri":  claudeOAuthRedirectURI,
		"code_verifier": l.verifier,
	})
	if err != nil {
		return config.OAuthToken{}, err
	}
	if err := config.SaveOAuthTokenTo(agentOAuthCredsPath(), AgentOAuthAccountID, token); err != nil {
		return config.OAuthToken{}, fmt.Errorf("claude_code: saving sign-in: %w", err)
	}
	return token, nil
}

func parsePastedAuthCode(pasted string) (code, state string, err error) {
	s := strings.TrimSpace(pasted)
	if u, perr := url.Parse(s); perr == nil && u.Scheme != "" && u.Host != "" {
		code, state = u.Query().Get("code"), u.Query().Get("state")
	} else if c, st, ok := strings.Cut(s, "#"); ok {
		code, state = c, st
	} else {
		code = s
	}
	if code == "" {
		return "", "", fmt.Errorf("claude_code: no authorization code found in input")
	}
	return code, state, nil
}

// HasAgentSignIn reports whether agentusage has its own Claude sign-in stored,
// as opposed to borrowing the Claude Code CLI's token.
func HasAgentSignIn() bool {
	_, err := loadAgentToken()
	return err == nil
}

// signInExpiredCodes are the token-endpoint errors that mean the refresh token
// itself is dead. Anything else (outage, rate limit, garbage) fails only this
// attempt, and the next poll tries again.
var signInExpiredCodes = []string{"invalid_grant", "refresh_token_expired", "refresh_token_reused", "refresh_token_invalidated"}

func postClaudeToken(ctx context.Context, fields map[string]string) (config.OAuthToken, error) {
	var tr struct {
		AccessToken  string  `json:"access_token"`
		RefreshToken string  `json:"refresh_token"`
		ExpiresIn    float64 `json:"expires_in"`
		Scope        string  `json:"scope"`
	}
	_, err := shared.Request(ctx, &http.Client{Timeout: 15 * time.Second}, http.MethodPost, claudeOAuthTokenURL, "", nil, fields, &tr)
	var httpErr *shared.HTTPError
	if errors.As(err, &httpErr) {
		if fields["grant_type"] == "refresh_token" && slices.Contains(signInExpiredCodes, oauthErrorCode(httpErr.Body)) {
			return config.OAuthToken{}, ErrAgentOAuthSignInExpired
		}
		err = fmt.Errorf("%w: %s", err, shared.Truncate(strings.TrimSpace(httpErr.Body), 300))
	} else if err == nil && tr.AccessToken == "" {
		err = errors.New("no access token in response")
	}
	if err != nil {
		return config.OAuthToken{}, fmt.Errorf("claude_code: token endpoint: %w", err)
	}
	token := config.OAuthToken{AccessToken: tr.AccessToken, RefreshToken: tr.RefreshToken, Scope: tr.Scope}
	if tr.ExpiresIn > 0 {
		token.ExpiresAt = time.Now().Add(time.Duration(tr.ExpiresIn * float64(time.Second))).UTC().Format(time.RFC3339)
	}
	return token, nil
}

// oauthErrorCode reads {"error":"code"} or {"error":{"type":..,"code":..}}.
func oauthErrorCode(body string) string {
	var flat struct{ Error string }
	if json.Unmarshal([]byte(body), &flat) == nil {
		return flat.Error
	}
	var nested struct{ Error struct{ Type, Code string } }
	_ = json.Unmarshal([]byte(body), &nested)
	return cmp.Or(nested.Error.Code, nested.Error.Type)
}

// agentOAuthNeedsRefresh reports whether the token is expired or about to be.
// A token with no recorded expiry is used until the API refuses it.
func agentOAuthNeedsRefresh(t config.OAuthToken, now time.Time) bool {
	exp, err := time.Parse(time.RFC3339, t.ExpiresAt)
	return t.ExpiresAt != "" && (err != nil || !exp.After(now.Add(agentOAuthRefreshMargin)))
}

func loadAgentToken() (config.OAuthToken, error) {
	tok, ok, err := config.LoadOAuthTokenFrom(agentOAuthCredsPath(), AgentOAuthAccountID)
	if err != nil {
		return tok, fmt.Errorf("claude_code: reading sign-in: %w", err)
	}
	if !ok || tok.AccessToken == "" {
		return tok, ErrAgentOAuthNotSignedIn
	}
	return tok, nil
}

// agentOAuthMu serializes renewals within this process; a best-effort file
// lock beside the credentials file does the same across processes (daemon, `agentusage get`, the TUI), since
// a refresh token is single-use and two concurrent renewals would kill it.
var agentOAuthMu sync.Mutex

// agentOAuthAccessToken returns a usable access token from agentusage's own
// sign-in, renewing it first when it is about to expire or when force is set
// (the API just refused it with 401).
func agentOAuthAccessToken(ctx context.Context, force bool) (string, error) {
	tok, err := loadAgentToken()
	if err != nil {
		return "", err
	}
	if !force && !agentOAuthNeedsRefresh(tok, time.Now()) {
		return tok.AccessToken, nil
	}

	agentOAuthMu.Lock()
	defer agentOAuthMu.Unlock()
	fl := flock.New(agentOAuthCredsPath() + ".claude-oauth.lock")
	_ = fl.Lock() // if the file lock can't be taken, proceed unlocked
	defer fl.Unlock()

	// Re-read under the lock: another process may have renewed it already.
	current, err := loadAgentToken()
	if err != nil {
		return "", err
	}
	if !agentOAuthNeedsRefresh(current, time.Now()) && (!force || current.AccessToken != tok.AccessToken) {
		return current.AccessToken, nil
	}
	if current.RefreshToken == "" {
		return "", ErrAgentOAuthSignInExpired
	}
	renewed, err := postClaudeToken(ctx, map[string]string{
		"grant_type":    "refresh_token",
		"refresh_token": current.RefreshToken,
		"client_id":     claudeOAuthClientID,
		"scope":         claudeOAuthScope,
	})
	if err != nil {
		return "", err
	}
	renewed.RefreshToken = cmp.Or(renewed.RefreshToken, current.RefreshToken)
	renewed.Scope = cmp.Or(renewed.Scope, current.Scope)
	if err := config.SaveOAuthTokenTo(agentOAuthCredsPath(), AgentOAuthAccountID, renewed); err != nil {
		return "", fmt.Errorf("claude_code: saving renewed sign-in: %w", err)
	}
	return renewed.AccessToken, nil
}
