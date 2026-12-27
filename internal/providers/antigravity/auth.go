package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/flock"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

const (
	tokenEndpoint  = "https://oauth2.googleapis.com/token"
	oauthTokenFile = "antigravity-oauth-token"
	// agy 1.6 signs in to this file instead, and prefers it when both exist.
	unifiedTokenFile = oauthTokenFile + "-unified"
	tokenExpirySkew  = 60 * time.Second

	oauthClientIDEnv          = "OPENUSAGE_ANTIGRAVITY_CLIENT_ID"
	oauthClientSecretEnv      = "OPENUSAGE_ANTIGRAVITY_CLIENT_SECRET"
	oauthClientIDEnvAlias     = "ANTIGRAVITY_CLIENT_ID"
	oauthClientSecretEnvAlias = "ANTIGRAVITY_CLIENT_SECRET"

	// The antigravity CLI authenticates through Google's installed-application
	// OAuth client whose id/secret ship inside the public CLI binary itself
	// (same model as gcloud's bundled client). When env vars are unset, the
	// fallback extracts that client from the local CLI binary so token
	// refresh works out of the box; the env vars override for custom or
	// enterprise clients.
)

type oauthClient struct{ id, secret string }

var cliOAuthClientOnce sync.Once
var cliOAuthClientCandidates []oauthClient

// workingClients maps each refresh token to the client that issued it: old and
// unified sign-ins use different ones.
var workingClients sync.Map

// cliOAuthClientPath returns the antigravity CLI binary to scan for the
// embedded installed-application OAuth client. Tests override this.
var cliOAuthClientPath = func() string {
	if p, err := exec.LookPath("agy"); err == nil {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".local", "bin", "agy")
	}
	return ""
}

var (
	clientIDRe = regexp.MustCompile(`\d{10,14}-[a-z0-9]+\.apps\.googleusercontent\.com`)
	// A client secret is the prefix plus 28 characters. The string table has
	// no delimiter after it, so match exactly that length.
	clientSecretRe = regexp.MustCompile(`GOCSPX-[A-Za-z0-9_-]{28}`)
)

// extractCLIOAuthClientCandidates scans a binary for every id/secret pairing
// of the OAuth clients the antigravity CLI ships with. The values are public,
// but deliberately not embedded in this repository to stay clear of GitHub
// push protection.
func extractCLIOAuthClientCandidates(path string) []oauthClient {
	data, err := os.ReadFile(path)
	if err != nil || len(data) < 1024 {
		return nil
	}
	ids := clientIDRe.FindAllString(string(data), -1)
	slices.Sort(ids)
	var pairs []oauthClient
	for _, id := range slices.Compact(ids) {
		for _, secret := range clientSecretRe.FindAllString(string(data), -1) {
			pairs = append(pairs, oauthClient{id, secret})
		}
	}
	return pairs
}

// AuthError represents an authentication condition requiring user action (non-retryable).
type AuthError struct {
	Reason     string
	StatusCode int
	Message    string
}

func (e *AuthError) Error() string {
	return e.Message
}

type oauthTokenFilePayload struct {
	rawTop   map[string]json.RawMessage
	rawToken map[string]json.RawMessage
	Token    oauthToken `json:"token"`
}

type oauthToken struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	TokenType    string `json:"token_type,omitempty"`
	Expiry       string `json:"expiry,omitempty"`
}

var pathLocks sync.Map // cleaned token path -> *sync.Mutex

// lockTokenFile serializes refreshes of one token file: a mutex per path
// within this process and a best-effort file lock across processes, since a
// refresh token can be single-use. If the file lock can't be taken, the
// caller proceeds holding only the in-process mutex.
func lockTokenFile(path string) func() {
	canonical := filepath.Clean(path)
	mu, _ := pathLocks.LoadOrStore(canonical, &sync.Mutex{})
	memLock := mu.(*sync.Mutex)
	memLock.Lock()
	fl := flock.New(canonical + ".lock")
	_ = fl.Lock()
	return func() {
		_ = fl.Unlock()
		memLock.Unlock()
	}
}

func configDir(acct core.AccountConfig) string {
	if dir := strings.TrimSpace(acct.Path("config_dir", "")); dir != "" {
		return dir
	}
	home, _ := os.UserHomeDir()
	box := boxFromAccount(acct)
	switch {
	case home == "":
		return ""
	case box != "":
		return filepath.Join(home, ".agy-containers", box, ".gemini", "antigravity-cli")
	case strings.TrimSpace(acct.ID) == defaultAccountID:
		return filepath.Join(home, ".gemini", "antigravity-cli")
	}
	return ""
}

// BoxStatus reports how far the agy-box profile ~/.agy-containers/<box> is
// set up: "Ready", "Authenticated" or "Initialized".
func BoxStatus(box string) string {
	home, _ := os.UserHomeDir()
	return boxStatus(filepath.Join(home, ".agy-containers", box))
}

func boxStatus(profileDir string) string {
	isFile := func(elem ...string) bool {
		return fileExists(filepath.Join(append([]string{profileDir, ".gemini"}, elem...)...))
	}
	if tokenFile := TokenFile(filepath.Join(profileDir, ".gemini", "antigravity-cli")); isFile("antigravity-cli", filepath.Base(tokenFile)) {
		if p, err := loadOAuthToken(tokenFile); err == nil &&
			strings.TrimSpace(p.Token.AccessToken) != "" {
			return "Ready"
		}
		return "Authenticated"
	}
	if isFile("oauth_creds.json") || isFile("gemini-credentials.json") {
		return "Authenticated"
	}
	return "Initialized"
}

func tokenFilePath(acct core.AccountConfig) string {
	if override := strings.TrimSpace(acct.Path("oauth_token_file", "")); override != "" {
		return override
	}
	if dir := configDir(acct); dir != "" {
		return TokenFile(dir)
	}
	return ""
}

// TokenFile is the sign-in agy uses in an antigravity-cli folder.
func TokenFile(dir string) string {
	if unified := filepath.Join(dir, unifiedTokenFile); fileExists(unified) {
		return unified
	}
	return filepath.Join(dir, oauthTokenFile)
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// boxFromAccount is the account's box by hint or antigravity-<box> ID.
func boxFromAccount(acct core.AccountConfig) string {
	if name := strings.TrimSpace(acct.Hint("box_name", "")); name != "" {
		return name
	}
	box, _ := strings.CutPrefix(strings.TrimSpace(acct.ID), "antigravity-")
	if box == strings.TrimSpace(acct.ID) {
		return ""
	}
	return box
}

// boxName also recognises a config dir inside ~/.agy-containers/<box>.
func boxName(acct core.AccountConfig) string {
	if name := boxFromAccount(acct); name != "" {
		return name
	}
	parts := strings.Split(filepath.ToSlash(configDir(acct)), "/")
	if i := slices.Index(parts, ".agy-containers"); i >= 0 && i+3 < len(parts) {
		return parts[i+1]
	}
	return ""
}

func loadOAuthToken(path string) (oauthTokenFilePayload, error) {
	var p oauthTokenFilePayload
	data, err := os.ReadFile(path)
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(data, &p.rawTop); err != nil {
		return p, fmt.Errorf("parse oauth token file: %w", err)
	}
	tokenData, nested := p.rawTop["token"]
	if !nested {
		tokenData, nested = p.rawTop["Token"]
	}
	if !nested {
		tokenData = data // older files hold the token fields at the top level
	}
	if err := json.Unmarshal(tokenData, &p.rawToken); err != nil {
		return p, fmt.Errorf("parse token field: %w", err)
	}
	if err := json.Unmarshal(tokenData, &p.Token); err != nil {
		return p, fmt.Errorf("parse token details: %w", err)
	}
	if !nested && p.Token.AccessToken == "" {
		return p, errors.New("missing token in oauth token file")
	}
	return p, nil
}

// writeOAuthToken saves the token, keeping fields this program doesn't know.
func writeOAuthToken(path string, payload oauthTokenFilePayload) error {
	top, token := maps.Clone(payload.rawTop), maps.Clone(payload.rawToken)
	if top == nil {
		top = map[string]json.RawMessage{}
	}
	if token == nil {
		token = map[string]json.RawMessage{}
	}
	for key, value := range map[string]string{
		"access_token":  payload.Token.AccessToken,
		"refresh_token": payload.Token.RefreshToken,
		"token_type":    payload.Token.TokenType,
		"expiry":        payload.Token.Expiry,
	} {
		if value != "" {
			token[key], _ = json.Marshal(value) // strings always marshal
		}
	}
	var err error
	if top["token"], err = json.Marshal(token); err != nil {
		return err
	}
	data, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return core.WriteFileAtomic(path, append(data, '\n'))
}

func tokenExpired(tok oauthToken, now time.Time) bool {
	if strings.TrimSpace(tok.AccessToken) == "" {
		return true
	}
	expiry, err := time.Parse(time.RFC3339, strings.TrimSpace(tok.Expiry))
	return err == nil && !expiry.After(now.Add(tokenExpirySkew))
}

// clientCandidates returns the client from the env vars, or every pairing
// found in the CLI binary, scanned once.
func clientCandidates() []oauthClient {
	id := core.FirstNonEmpty(os.Getenv(oauthClientIDEnv), os.Getenv(oauthClientIDEnvAlias))
	secret := core.FirstNonEmpty(os.Getenv(oauthClientSecretEnv), os.Getenv(oauthClientSecretEnvAlias))
	if id != "" && secret != "" {
		return []oauthClient{{id, secret}}
	}
	cliOAuthClientOnce.Do(func() {
		cliOAuthClientCandidates = extractCLIOAuthClientCandidates(cliOAuthClientPath())
	})
	return cliOAuthClientCandidates
}

// refreshAccessToken refreshes via the token endpoint, probing extracted
// candidate pairs when the pairing is ambiguous: a wrong pair moves on to the
// next, anything else fails. The pair that works is remembered for this token.
func refreshAccessToken(ctx context.Context, refreshToken string, client *http.Client) (oauthToken, error) {
	var err error = &AuthError{
		Reason:  "unconfigured_client",
		Message: fmt.Sprintf("oauth client not configured (%s / %s)", oauthClientIDEnv, oauthClientSecretEnv),
	}
	pairs := clientCandidates()
	if known, ok := workingClients.Load(refreshToken); ok && slices.Contains(pairs, known.(oauthClient)) {
		pairs = []oauthClient{known.(oauthClient)}
	}
	for _, pair := range pairs {
		var tok oauthToken
		var authErr *AuthError
		tok, err = refreshAccessTokenWithBackoff(ctx, refreshToken, client, pair)
		if err == nil {
			workingClients.Store(refreshToken, pair)
			return tok, nil
		}
		if !errors.As(err, &authErr) || !wrongClientPairing(authErr.Reason) {
			break
		}
	}
	return oauthToken{}, err
}

// wrongClientPairing reports whether a token-endpoint error means this
// (id, secret) candidate isn't the CLI's real client, so the next should be
// probed. Google answers a mismatched id/secret with invalid_client, and a
// valid secret paired with another project's id with unauthorized_client.
func wrongClientPairing(reason string) bool {
	return reason == "invalid_client" || reason == "unauthorized_client"
}

// refreshAccessTokenWithBackoff retries once unless the sign-in was refused.
func refreshAccessTokenWithBackoff(ctx context.Context, refreshToken string, client *http.Client, pair oauthClient) (oauthToken, error) {
	tok, err := doTokenRefreshRequest(ctx, refreshToken, client, pair)
	var authErr *AuthError
	if err == nil || errors.As(err, &authErr) {
		return tok, err
	}
	select {
	case <-time.After(100 * time.Millisecond):
		return doTokenRefreshRequest(ctx, refreshToken, client, pair)
	case <-ctx.Done():
		return oauthToken{}, ctx.Err()
	}
}

func doTokenRefreshRequest(ctx context.Context, refreshToken string, client *http.Client, pair oauthClient) (oauthToken, error) {
	var decoded struct {
		oauthToken
		ExpiresIn int64 `json:"expires_in"`
	}
	_, err := shared.Request(ctx, client, http.MethodPost, tokenEndpoint, "", nil, url.Values{
		"client_id":     {pair.id},
		"client_secret": {pair.secret},
		"refresh_token": {refreshToken},
		"grant_type":    {"refresh_token"},
	}, &decoded)
	var httpErr *shared.HTTPError
	if errors.As(err, &httpErr) && (httpErr.StatusCode == http.StatusBadRequest || httpErr.StatusCode == http.StatusUnauthorized) {
		payload := struct {
			Error string `json:"error"`
		}{"invalid_grant"}
		_ = json.Unmarshal([]byte(httpErr.Body), &payload)
		return oauthToken{}, &AuthError{
			Reason:     payload.Error,
			StatusCode: httpErr.StatusCode,
			Message:    fmt.Sprintf("token refresh rejected (HTTP %d: %s)", httpErr.StatusCode, payload.Error),
		}
	}
	if err != nil {
		return oauthToken{}, fmt.Errorf("token refresh: %w", err)
	}
	tok := decoded.oauthToken
	if strings.TrimSpace(tok.AccessToken) == "" {
		return oauthToken{}, errors.New("empty access_token in refresh response")
	}
	tok.Expiry = ""
	if decoded.ExpiresIn > 0 {
		tok.Expiry = time.Now().UTC().Add(time.Duration(decoded.ExpiresIn) * time.Second).Format(time.RFC3339Nano)
	}
	return tok, nil
}

// ensureAccessToken returns a usable access token, refreshing directly over HTTP when expired.
// If force is true, a token renewal is forced even if the local expiry is in the future.
func ensureAccessToken(ctx context.Context, acct core.AccountConfig, client *http.Client, force bool) (string, error) {
	path := tokenFilePath(acct)
	if path == "" {
		return "", &AuthError{
			Reason:  "no_path",
			Message: "oauth token path unavailable (set config_dir)",
		}
	}

	payload, err := loadOAuthToken(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", &AuthError{
				Reason:  "missing_file",
				Message: fmt.Sprintf("oauth token file missing: %s", path),
			}
		}
		return "", &AuthError{
			Reason:  "invalid_json",
			Message: fmt.Sprintf("parse oauth token file: %v", err),
		}
	}

	now := time.Now().UTC()
	if !force && !tokenExpired(payload.Token, now) {
		return payload.Token.AccessToken, nil
	}

	// Token expired or forced: coordinate per canonical path
	defer lockTokenFile(path)()

	// Re-read under lock in case another caller or process already refreshed it
	reloaded, err := loadOAuthToken(path)
	if err == nil {
		if !force && !tokenExpired(reloaded.Token, time.Now().UTC()) {
			return reloaded.Token.AccessToken, nil
		}
		if force && reloaded.Token.AccessToken != payload.Token.AccessToken && !tokenExpired(reloaded.Token, time.Now().UTC()) {
			return reloaded.Token.AccessToken, nil
		}
		payload = reloaded
	}

	refreshTok := strings.TrimSpace(payload.Token.RefreshToken)
	if refreshTok == "" {
		return "", &AuthError{
			Reason:  "no_refresh_token",
			Message: "token expired and no refresh token available; please sign in",
		}
	}

	newTok, refreshErr := refreshAccessToken(ctx, refreshTok, client)
	if refreshErr != nil {
		return "", refreshErr
	}

	if newTok.RefreshToken == "" {
		newTok.RefreshToken = refreshTok
	}
	payload.Token = newTok

	// Detect if an external process updated the file with a valid token while we refreshed
	if curPayload, curErr := loadOAuthToken(path); curErr == nil {
		if curPayload.Token.AccessToken != reloaded.Token.AccessToken && !tokenExpired(curPayload.Token, time.Now().UTC()) {
			return curPayload.Token.AccessToken, nil
		}
	}

	if writeErr := writeOAuthToken(path, payload); writeErr != nil {
		return "", fmt.Errorf("persist refreshed token: %w", writeErr)
	}

	return newTok.AccessToken, nil
}
