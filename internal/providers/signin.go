package providers

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

// oauthApp renews agentusage's own sign-ins to one provider. They are kept in
// credentials.json by account ID, apart from the CLIs' logins.
type oauthApp struct {
	lead  time.Duration // how long before it expires a token is renewed
	renew func(ctx context.Context, refreshToken string) (config.OAuthToken, error)
}

// call runs do with the account's access token: that of agentusage's own
// sign-in, or else the one cli reads. The CLI's is never renewed here: refresh
// tokens can work only once, so that would sign the CLI out.
func (app oauthApp) call(ctx context.Context, id string, cli func() (string, error), do func(token string) error) error {
	creds, err := config.LoadCredentials()
	if err != nil {
		return err
	}
	if creds.OAuth[id].AccessToken == "" {
		token, err := cli()
		if err != nil {
			return err
		}
		return do(token)
	}
	for _, refused := range []bool{false, true} {
		var token string
		if token, err = app.token(ctx, id, refused); err != nil {
			return err
		}
		if err = do(token); httpStatus(err) != http.StatusUnauthorized {
			break
		}
	}
	return err
}

// token returns the access token of agentusage's own sign-in, renewed when it
// is about to expire or the API refused it.
func (app oauthApp) token(ctx context.Context, id string, refused bool) (string, error) {
	load := func() (config.OAuthToken, error) {
		creds, err := config.LoadCredentials()
		return creds.OAuth[id], err
	}
	old, err := load()
	usable := func(t config.OAuthToken) bool {
		// A token without a known expiry is used until the API refuses it.
		expires, err := time.Parse(time.RFC3339, t.ExpiresAt)
		live := t.ExpiresAt == "" || err == nil && time.Until(expires) > app.lead
		return live && (!refused || t.AccessToken != old.AccessToken)
	}
	if err != nil || usable(old) {
		return old.AccessToken, err
	}

	lock, err := core.Lock(ctx, config.CredentialsPath()+"."+url.PathEscape(id)+".lock")
	if err != nil {
		return "", err
	}
	defer lock.Close()
	current, err := load()
	if err != nil || usable(current) { // renewed by another process meanwhile
		return current.AccessToken, err
	}
	if current.RefreshToken == "" {
		return "", signInError("sign-in expired")
	}
	// Not cut short with ctx: the old refresh token stops working as soon as
	// the server answers, so the answer has to be saved.
	renewed, err := app.renew(context.WithoutCancel(ctx), current.RefreshToken)
	if err != nil {
		if slices.Contains([]string{"invalid_grant", "token_expired", "refresh_token_expired", "refresh_token_reused", "refresh_token_invalidated"}, oauthErrorCode(err)) {
			err = signInError("sign-in expired")
		}
		return "", err
	}
	renewed.RefreshToken = cmp.Or(renewed.RefreshToken, current.RefreshToken)
	renewed.Scope = cmp.Or(renewed.Scope, current.Scope)
	// Persist under the credentials lock, but only if this refresh token is
	// still the one on disk. A login or logout that finished during renew must
	// win; overwriting it would discard the new sign-in or undo the logout.
	// Retry briefly: after rotation the old refresh token is already dead.
	var saved config.OAuthToken
	var replaced bool
	for attempt := 0; attempt < 4; attempt++ {
		saved, replaced, err = config.ReplaceOAuthToken(id, current, renewed)
		if err == nil {
			break
		}
		// Keep trying: renew already invalidated the previous refresh token.
		time.Sleep(time.Duration(attempt+1) * 50 * time.Millisecond)
	}
	if err != nil {
		// Not signInError: the renewal worked; a disk/lock failure must not wipe
		// last-good quotas as AUTH. The next poll may still need a re-login if
		// the provider rotated the refresh token and this write never landed.
		return "", fmt.Errorf("saving renewed sign-in: %w", err)
	}
	if !replaced {
		if saved.AccessToken == "" {
			return "", signInError("sign-in expired")
		}
		return saved.AccessToken, nil
	}
	return renewed.AccessToken, nil
}

// oauthErrorCode reads why a token endpoint refused: "error" is a code or an
// object with one.
func oauthErrorCode(err error) string {
	he := (*httpError)(nil)
	if !errors.As(err, &he) {
		return ""
	}
	var body object
	_ = json.Unmarshal([]byte(he.body), &body)
	return cmp.Or(body.str("error"), body.obj("error").str("code", "type"))
}

// requestToken asks a token endpoint for a sign-in.
func requestToken(ctx context.Context, address string, headers map[string]string, fields any) (config.OAuthToken, error) {
	var reply struct {
		AccessToken  string  `json:"access_token"`
		RefreshToken string  `json:"refresh_token"`
		Scope        string  `json:"scope"`
		ExpiresIn    float64 `json:"expires_in"`
		ShouldLogout bool    `json:"shouldLogout"` // Cursor ended the session
	}
	err := request(ctx, address, "", headers, fields, &reply)
	if reply.ShouldLogout {
		return config.OAuthToken{}, signInError("sign-in expired")
	}
	if err == nil && reply.AccessToken == "" {
		err = errors.New("no access token in the answer")
	}
	if err != nil {
		return config.OAuthToken{}, fmt.Errorf("token endpoint: %w", explain(err))
	}
	expires := jwtClaims(reply.AccessToken).time("exp")
	if reply.ExpiresIn > 0 {
		expires = time.Now().Add(time.Duration(reply.ExpiresIn * float64(time.Second)))
	}
	return newOAuthToken(reply.AccessToken, reply.RefreshToken, reply.Scope, expires), nil
}

func newOAuthToken(access, refresh, scope string, expires time.Time) config.OAuthToken {
	token := config.OAuthToken{AccessToken: access, RefreshToken: refresh, Scope: scope}
	if !expires.IsZero() {
		token.ExpiresAt = expires.UTC().Format(time.RFC3339)
	}
	return token
}

// jwtClaims reads what a token says about itself, or nothing if it isn't a
// JWT. The signature isn't checked, so use it only for hints.
func jwtClaims(token string) object {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil
	}
	payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims object
	_ = json.Unmarshal(payload, &claims)
	return claims
}

// needsSignIn reports whether only signing in again helps.
func needsSignIn(err error) bool {
	signIn := signInError("")
	return errors.As(err, &signIn) || httpStatus(err) == http.StatusUnauthorized || httpStatus(err) == http.StatusForbidden
}

func signInMessage(tool, accountID string) string {
	return tool + " sign-in needed: use Re-Auth or run `agentusage login " + accountID + "`"
}
