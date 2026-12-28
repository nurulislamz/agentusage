package providers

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
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	MinInterval: time.Minute, // the usage API turns away more frequent polls
	Fetch:       fetchClaude,
}

// Variables so tests can point them at their own server.
var (
	claudeUsageURL = "https://api.anthropic.com/api/oauth/usage"
	claudeTokenURL = "https://platform.claude.com/v1/oauth/token"
)

func fetchClaude(ctx context.Context, acct core.AccountConfig, last core.UsageSnapshot) (core.UsageSnapshot, error) {
	snap := core.NewUsageSnapshot(acct.Provider, acct.ID)
	home, _ := os.UserHomeDir()
	var who claudeAccount
	if err := readJSON(cmp.Or(acct.ProviderPaths["account_config"], filepath.Join(home, ".claude.json")), &who); err != nil {
		snap.Message = "No Claude Code stats data accessible"
		return snap, err
	}
	snap.Status, snap.Message = core.StatusOK, "Claude Code CLI"
	snap.SetAttribute("plan_type", who.plan())
	if who.OAuthAccount.OrganizationUUID == "" {
		return snap, nil
	}

	// A token source that worked is used alone until it fails, so that a dead
	// sign-in isn't retried on every poll.
	const source = "quota_source"
	var errs []error
	for _, src := range claudeTokenSources {
		if known := last.Attributes[source]; known != "" && known != src.name {
			continue
		}
		usage, err := src.usage(ctx)
		if err == nil {
			snap.SetAttribute(source, src.name)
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
		errs = append(errs, fmt.Errorf("%s: %w", src.name, err))
		// Another token won't help against a network failure or rate limit.
		if netErr := (*url.Error)(nil); errors.As(err, &netErr) || httpStatus(err) == http.StatusTooManyRequests {
			break
		}
	}
	err := errors.Join(errs...)
	snap.Attributes[source] = "" // try them all next time
	if needed := signInError(""); errors.As(err, &needed) {
		snap.Message += " · live 5h/7d quota unavailable — run `agentusage login claude`"
	}
	return snap, err
}

// claudeAccount is the part of ~/.claude.json that says who is signed in.
type claudeAccount struct {
	HasAvailableSubscription bool `json:"hasAvailableSubscription"`
	OAuthAccount             struct {
		OrganizationUUID string `json:"organizationUuid"`
		OrganizationType string `json:"organizationType"` // "claude_pro", "claude_max", ...
		BillingType      string `json:"billingType"`
	} `json:"oauthAccount"`
}

// plan reads organizationType, or the subscription flag of older builds.
func (c claudeAccount) plan() string {
	billing := strings.ToLower(c.OAuthAccount.BillingType)
	if plan, ok := strings.CutPrefix(strings.ToLower(c.OAuthAccount.OrganizationType), "claude_"); ok && plan != "" {
		return plan
	}
	switch {
	case c.HasAvailableSubscription && strings.HasPrefix(billing, "stripe") && !strings.Contains(billing, "subscription"):
		return "pro"
	case c.HasAvailableSubscription, strings.Contains(billing, "subscription"):
		return "subscription"
	}
	return ""
}

// claudeTokenSource is one way to get an access token for the usage API. renew
// asks for a new one after the API refused the last.
type claudeTokenSource struct {
	name  string
	token func(ctx context.Context, renew bool) (string, error)
}

// agentusage's own sign-in comes first because it renews itself.
var claudeTokenSources = []claudeTokenSource{{"agent-oauth", claudeAgentToken}, {"oauth", claudeCLIToken}}

func (src claudeTokenSource) usage(ctx context.Context) (usage object, err error) {
	for _, renew := range []bool{false, true} {
		token, tokenErr := src.token(ctx, renew)
		if tokenErr != nil {
			return nil, errors.Join(tokenErr, err)
		}
		err = explain(request(ctx, claudeUsageURL, token, map[string]string{"anthropic-beta": "oauth-2025-04-20"}, nil, &usage))
		if httpStatus(err) != http.StatusUnauthorized {
			break
		}
	}
	return usage, err
}

// claudeCLIToken borrows the Claude Code CLI's token. An expired or refused
// one is renewed by the CLI itself: its refresh tokens work only once, so
// using them here would sign it out.
func claudeCLIToken(ctx context.Context, renew bool) (string, error) {
	token, expired, err := readClaudeCLIToken()
	if renew || expired {
		// Not cut short with ctx, which could lose the CLI's new token.
		renewCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		// `claude auth status` renews the token as a side effect.
		runErr := exec.CommandContext(renewCtx, cmp.Or(FindBinary("claude"), "claude"), "auth", "status").Run()
		if runErr != nil && renew {
			return "", fmt.Errorf("claude auth status: %w", runErr)
		}
		token, expired, err = readClaudeCLIToken()
	}
	if err == nil && expired {
		err = errors.New("the Claude Code sign-in has expired (using Claude Code renews it)")
	}
	return token, err
}

func readClaudeCLIToken() (token string, expired bool, err error) {
	home, _ := os.UserHomeDir()
	var creds struct {
		ClaudeAiOauth struct {
			AccessToken string `json:"accessToken"`
			ExpiresAt   int64  `json:"expiresAt"` // unix millis
		} `json:"claudeAiOauth"`
	}
	if err := readJSON(filepath.Join(home, ".claude", ".credentials.json"), &creds); err != nil {
		return "", false, fmt.Errorf("reading the Claude Code sign-in: %w", err)
	}
	oauth := creds.ClaudeAiOauth
	if oauth.AccessToken == "" {
		return "", false, errors.New("not signed in to Claude Code")
	}
	return oauth.AccessToken, oauth.ExpiresAt > 0 && time.Now().UnixMilli() >= oauth.ExpiresAt, nil
}

// agentusage's own sign-in, made by `agentusage login claude` with the public
// Claude Code client ID. It asks only for the scope the usage API needs and is
// kept in credentials.json, where it can be renewed without the CLI.

const (
	// ClaudeSignIn is the key of the sign-in in credentials.json.
	ClaudeSignIn = "claude-code"

	claudeClientID    = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
	claudeScope       = "user:profile"
	claudeRedirectURI = "https://platform.claude.com/oauth/code/callback"
)

// ClaudeSignedIn reports whether agentusage has its own Claude sign-in.
func ClaudeSignedIn() bool {
	creds, _ := config.LoadCredentials()
	return creds.OAuth[ClaudeSignIn].AccessToken != ""
}

func claudeAgentToken(ctx context.Context, renew bool) (string, error) {
	load := func() (config.OAuthToken, error) {
		creds, err := config.LoadCredentials()
		if err == nil && creds.OAuth[ClaudeSignIn].AccessToken == "" {
			err = signInError("not signed in (run `agentusage login claude`)")
		}
		return creds.OAuth[ClaudeSignIn], err
	}
	old, err := load()
	usable := func(t config.OAuthToken) bool {
		// A token without a known expiry is used until the API refuses it.
		expires, err := time.Parse(time.RFC3339, t.ExpiresAt)
		live := t.ExpiresAt == "" || err == nil && time.Until(expires) > 5*time.Minute
		return live && (!renew || t.AccessToken != old.AccessToken)
	}
	if err != nil || usable(old) {
		return old.AccessToken, err
	}

	lock, err := core.Lock(ctx, config.CredentialsPath()+".claude-oauth.lock")
	if err != nil {
		return "", err
	}
	defer lock.Close()
	current, err := load()
	if err != nil || usable(current) { // renewed by another process meanwhile
		return current.AccessToken, err
	}
	if current.RefreshToken == "" {
		return "", signInError("Claude sign-in expired (run `agentusage login claude`)")
	}
	// Not cut short with ctx: the old refresh token stops working as soon as
	// the server answers, so the answer has to be saved.
	renewed, err := requestClaudeToken(context.WithoutCancel(ctx), map[string]string{
		"grant_type":    "refresh_token",
		"refresh_token": current.RefreshToken,
		"client_id":     claudeClientID,
		"scope":         claudeScope,
	})
	if err != nil {
		return "", err
	}
	renewed.RefreshToken = cmp.Or(renewed.RefreshToken, current.RefreshToken)
	renewed.Scope = cmp.Or(renewed.Scope, current.Scope)
	return renewed.AccessToken, config.SaveOAuthToken(ClaudeSignIn, renewed)
}

func requestClaudeToken(ctx context.Context, fields map[string]string) (token config.OAuthToken, err error) {
	var reply struct {
		AccessToken  string  `json:"access_token"`
		RefreshToken string  `json:"refresh_token"`
		Scope        string  `json:"scope"`
		ExpiresIn    float64 `json:"expires_in"`
	}
	err = request(ctx, claudeTokenURL, "", nil, fields, &reply)
	if he := (*httpError)(nil); errors.As(err, &he) {
		// The error is a code or an object with one.
		var flat struct{ Error string }
		var nested struct{ Error struct{ Type, Code string } }
		_ = json.Unmarshal([]byte(he.body), &flat)
		_ = json.Unmarshal([]byte(he.body), &nested)
		code := cmp.Or(flat.Error, nested.Error.Code, nested.Error.Type)
		if slices.Contains([]string{"invalid_grant", "refresh_token_expired", "refresh_token_reused", "refresh_token_invalidated"}, code) &&
			fields["grant_type"] == "refresh_token" {
			return token, signInError("Claude sign-in expired (run `agentusage login claude`)")
		}
	}
	if err == nil && reply.AccessToken == "" {
		err = errors.New("no access token in the answer")
	}
	if err != nil {
		return token, fmt.Errorf("claude_code: token endpoint: %w", explain(err))
	}
	token = config.OAuthToken{AccessToken: reply.AccessToken, RefreshToken: reply.RefreshToken, Scope: reply.Scope}
	if reply.ExpiresIn > 0 {
		token.ExpiresAt = time.Now().Add(time.Duration(reply.ExpiresIn * float64(time.Second))).UTC().Format(time.RFC3339)
	}
	return token, nil
}

// ClaudeLogin is a sign-in in progress: the page to open, and what is needed
// to redeem the code it shows (PKCE).
type ClaudeLogin struct {
	URL             string
	state, verifier string
}

func NewClaudeLogin() *ClaudeLogin {
	// PKCE wants a verifier of 43-128 characters; one rand.Text is 26.
	l := &ClaudeLogin{state: rand.Text(), verifier: rand.Text() + rand.Text()}
	challenge := sha256.Sum256([]byte(l.verifier))
	l.URL = "https://claude.ai/oauth/authorize?" + url.Values{
		"code":                  {"true"},
		"client_id":             {claudeClientID},
		"response_type":         {"code"},
		"redirect_uri":          {claudeRedirectURI},
		"scope":                 {claudeScope},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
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
