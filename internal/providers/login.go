package providers

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

// WebLogin is a sign-in the user approves on the provider's page.
type WebLogin struct {
	URL       string
	Code      string // to enter on the page, if any
	accountID string
	wait      func(context.Context) (config.OAuthToken, error)
}

// StartWebLogin starts agentusage's own sign-in to a Codex or Cursor account.
func StartWebLogin(ctx context.Context, acct core.AccountConfig) (WebLogin, error) {
	var l WebLogin
	var err error
	switch acct.Provider {
	case "codex":
		l, err = startCodexLogin(ctx)
	case "cursor":
		l = startCursorLogin()
	default:
		err = fmt.Errorf("no web sign-in for %s", acct.Provider)
	}
	l.accountID = acct.ID
	return l, err
}

// Wait returns once the user has approved and the sign-in is saved.
func (l WebLogin) Wait(ctx context.Context) error {
	token, err := l.wait(ctx)
	if err != nil {
		return err
	}
	return config.SaveOAuthToken(l.accountID, token)
}

// pollLogin asks until the user has approved. Until then the answer is 403 or
// 404; a network failure or outage doesn't end the sign-in either.
func pollLogin(ctx context.Context, every time.Duration, ask func() error) error {
	for {
		err := ask()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		status, netErr := httpStatus(err), (*url.Error)(nil)
		pending := status == http.StatusForbidden || status == http.StatusNotFound || status == http.StatusTooManyRequests || status >= 500
		if err == nil || !pending && !errors.As(err, &netErr) {
			return explain(err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(every):
		}
	}
}

func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// LoginCommand is how agy signs in to one account.
type LoginCommand struct {
	Name, Link string
	Args, Env  []string
}

// AntigravityLogin points agy at the account's own profile folder.
func AntigravityLogin(acct core.AccountConfig) (LoginCommand, error) {
	env, err := agyEnv(acct)
	return LoginCommand{Name: "agy", Args: []string{"login", "--no-browser"}, Env: env, Link: "https://accounts.google.com/"}, err
}

// agyEnv makes agy use the account's own profile folder.
func agyEnv(acct core.AccountConfig) ([]string, error) {
	home, ok := strings.CutSuffix(filepath.Clean(acct.ConfigDir), "/.gemini/antigravity-cli")
	if !filepath.IsAbs(acct.ConfigDir) || !ok {
		return nil, fmt.Errorf("can't tell which profile folder %s uses", acct.ID)
	}
	env := []string{"HOME=" + home, "AGY_CLI_DISABLE_AUTO_UPDATE=true"}
	// Boxes must keep tokens in files: the OS keyring is shared by every profile
	// and the host. The host account leaves agy's normal keyring preference alone,
	// or a desktop sign-in that never wrote files looks signed-out on every poll.
	if host, _ := os.UserHomeDir(); home != filepath.Clean(host) {
		env = append(env, "AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1")
	}
	// Wrapper scripts often locate agy-real via $HOME, which points at the box folder here.
	if os.Getenv("AGY_REAL_BIN") == "" {
		if real := FindBinary("agy-real"); real != "" {
			env = append(env, "AGY_REAL_BIN="+real)
		}
	}
	return env, nil
}
