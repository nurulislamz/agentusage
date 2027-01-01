package providers

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

var claude = core.Provider{
	ID: "claude_code", Name: "Claude Code CLI",
	Quotas: [][2]string{
		{"usage_five_hour", "Usage"},
		{"usage_seven_day", "Usage"},
		{"usage_seven_day_sonnet", "Sonnet Usage"},
		{"usage_seven_day_opus", "Opus Usage"},
		{"usage_seven_day_cowork", "Team Usage"},
	},
	MinInterval: 2 * time.Minute, // the usage API allows about 30 requests an hour
	Fetch:       fetchClaude,
}

// Variables so tests can point them at their own server.
var (
	claudeUsageURL   = "https://api.anthropic.com/api/oauth/usage"
	claudeProfileURL = "https://api.anthropic.com/api/oauth/profile"
	claudeTokenURL   = "https://platform.claude.com/v1/oauth/token"
)

func fetchClaude(ctx context.Context, acct core.AccountConfig, last core.UsageSnapshot) (core.UsageSnapshot, error) {
	snap := core.NewUsageSnapshot(acct.Provider, acct.ID)
	snap.Status, snap.Message = core.StatusOK, "Claude Code CLI"
	headers := map[string]string{"anthropic-beta": "oauth-2025-04-20"}
	var usage object
	err := claudeApp.call(ctx, ClaudeSignIn, claudeCLIToken, func(token string) error {
		if err := request(ctx, claudeUsageURL, token, headers, nil, &usage); err != nil {
			return explain(err)
		}
		// Plans rarely change, and the usage API allows few requests.
		const plan, checkedAt = "plan_type", "plan_checked_at"
		snap.SetAttribute(plan, last.Attributes[plan])
		snap.SetAttribute(checkedAt, last.Attributes[checkedAt])
		if checked, _ := time.Parse(time.RFC3339, last.Attributes[checkedAt]); time.Since(checked) > time.Hour {
			var profile object
			if err := request(ctx, claudeProfileURL, token, headers, nil, &profile); err != nil {
				snap.Diagnostics["profile_error"] = err.Error()
				return nil
			}
			// "claude_pro", "claude_max", ...
			name, _ := strings.CutPrefix(profile.obj("organization").str("organization_type"), "claude_")
			snap.Attributes[plan], snap.Attributes[checkedAt] = name, time.Now().UTC().Format(time.RFC3339)
		}
		return nil
	})
	if needsSignIn(err) {
		snap.Message += " · live 5h/7d quota unavailable — run `agentusage login claude`"
	}
	if err != nil {
		return snap, err
	}
	for _, w := range [][2]string{
		{"five_hour", "5h"}, {"seven_day", "7d"}, {"seven_day_sonnet", "7d-sonnet"},
		{"seven_day_opus", "7d-opus"}, {"seven_day_cowork", "7d-cowork"},
	} {
		bucket := usage.obj(w[0])
		if used, ok := bucket.num("utilization"); ok {
			snap.SetQuota("usage_"+w[0], w[1], 100-used, bucket.time("resets_at"))
		}
	}
	return snap, nil
}

// claudeCLIToken borrows the Claude Code CLI's token, which works until it
// expires or the CLI replaces it.
func claudeCLIToken() (string, error) {
	home, _ := os.UserHomeDir()
	var creds struct {
		ClaudeAiOauth struct {
			AccessToken string `json:"accessToken"`
			ExpiresAt   int64  `json:"expiresAt"` // unix millis
		} `json:"claudeAiOauth"`
	}
	err := readJSON(filepath.Join(home, ".claude", ".credentials.json"), &creds)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("reading the Claude Code sign-in: %w", err)
	}
	oauth := creds.ClaudeAiOauth
	if oauth.AccessToken == "" {
		return "", signInError("not signed in")
	}
	if oauth.ExpiresAt > 0 && time.Now().UnixMilli() >= oauth.ExpiresAt {
		return "", signInError("the Claude Code sign-in has expired (using Claude Code renews it)")
	}
	return oauth.AccessToken, nil
}

// agentusage's own sign-in, made by `agentusage login claude` with the public
// Claude Code client ID. It asks only for the scope the usage API needs.

const (
	// ClaudeSignIn is the key of the sign-in in credentials.json.
	ClaudeSignIn = "claude-code"

	claudeClientID    = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
	claudeScope       = "user:profile"
	claudeRedirectURI = "https://platform.claude.com/oauth/code/callback"

	// Cloudflare answers other user agents with 429 on the token endpoint.
	claudeUserAgent = "claude-cli/2.1.358 (external, cli)"
)

// ClaudeSignedIn reports whether agentusage has its own Claude sign-in.
func ClaudeSignedIn() bool {
	creds, _ := config.LoadCredentials()
	return creds.OAuth[ClaudeSignIn].AccessToken != ""
}

var claudeApp = oauthApp{
	lead: 5 * time.Minute,
	renew: func(ctx context.Context, refreshToken string) (config.OAuthToken, error) {
		return requestClaudeToken(ctx, map[string]string{
			"grant_type":    "refresh_token",
			"refresh_token": refreshToken,
			"client_id":     claudeClientID,
			"scope":         claudeScope,
		})
	},
}

func requestClaudeToken(ctx context.Context, fields map[string]string) (config.OAuthToken, error) {
	return requestToken(ctx, claudeTokenURL, map[string]string{"User-Agent": claudeUserAgent}, fields)
}

// ClaudeLogin is a sign-in in progress: the page to open, and what is needed
// to redeem the code it shows (PKCE).
type ClaudeLogin struct {
	URL             string
	state, verifier string
}

func NewClaudeLogin() *ClaudeLogin {
	// Claude Code sends a state of 43 characters; claude.ai rejected links with 26.
	// PKCE wants a verifier of 43-128 characters. One rand.Text is 26.
	l := &ClaudeLogin{state: (rand.Text() + rand.Text())[:43], verifier: rand.Text() + rand.Text()}
	l.URL = "https://claude.ai/oauth/authorize?" + url.Values{
		"code":                  {"true"},
		"client_id":             {claudeClientID},
		"response_type":         {"code"},
		"redirect_uri":          {claudeRedirectURI},
		"scope":                 {claudeScope},
		"code_challenge":        {pkceChallenge(l.verifier)},
		"code_challenge_method": {"S256"},
		"state":                 {l.state},
	}.Encode()
	return l
}

// Complete redeems what the user pasted, "code#state", a bare code or the full
// callback URL, and saves the sign-in.
func (l *ClaudeLogin) Complete(ctx context.Context, pasted string) (config.OAuthToken, error) {
	code, state, _ := strings.Cut(strings.TrimSpace(pasted), "#")
	if u, err := url.Parse(code); err == nil && u.Host != "" {
		code, state = u.Query().Get("code"), u.Query().Get("state")
	}
	if code == "" {
		return config.OAuthToken{}, errors.New("claude_code: no authorization code found in input")
	}
	if state != "" && state != l.state {
		return config.OAuthToken{}, errors.New("claude_code: state mismatch; start the sign-in again")
	}
	token, err := requestClaudeToken(ctx, map[string]string{
		"grant_type":    "authorization_code",
		"client_id":     claudeClientID,
		"code":          code,
		"state":         l.state,
		"redirect_uri":  claudeRedirectURI,
		"code_verifier": l.verifier,
	})
	if err != nil {
		return token, err
	}
	return token, config.SaveOAuthToken(ClaudeSignIn, token)
}
