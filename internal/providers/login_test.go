package providers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/testutil"
)

// jwt returns a token that expires after a duration, with other claims.
func jwt(name string, expires time.Duration, claims string) string {
	payload := fmt.Sprintf(`{"name":%q,"exp":%d%s}`, name, time.Now().Add(expires).Unix(), claims)
	return "x." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".x"
}

var uuid4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// Each path of the fake servers gives its replies in turn, and a renewal after
// the last one is refused.
func TestLoginAndRenewal(t *testing.T) {
	const account = `,"https://api.openai.com/auth":{"chatgpt_account_id":"acct"}`
	day := 24 * time.Hour
	codex, codexNext := jwt("first", time.Minute, account), jwt("second", time.Hour, account)
	cursor, cursorNext := jwt("first", 3*day, ""), jwt("second", 60*day, "") // renewed a week early
	for provider, tc := range map[string]struct {
		api     *string
		replies map[string][]any
		usage   string

		url, code     string
		metric        string
		first, second config.OAuthToken
		asked         []string // of the token endpoint
	}{
		"codex": {
			api: &codexAuthURL,
			replies: map[string][]any{
				"/api/accounts/deviceauth/usercode": {`{"device_auth_id":"id","user_code":"ABCD-12345","interval":"0.01"}`},
				"/api/accounts/deviceauth/token":    {400, 403, 503, `{"authorization_code":"code","code_verifier":"v"}`},
				"/oauth/token": {`{"access_token":"` + codex + `","refresh_token":"r1"}`, `{"access_token":"` + codexNext + `","refresh_token":"r2"}`,
					`{"error":{"code":"refresh_token_reused"}}`},
			},
			usage: `{"rate_limit":{"primary_window":{"used_percent":10}}}`,
			url:   "https://auth.openai.com/codex/device", code: "ABCD-12345", metric: "rate_limit_primary",
			first: config.OAuthToken{AccessToken: codex, RefreshToken: "r1"}, second: config.OAuthToken{AccessToken: codexNext, RefreshToken: "r2"},
			asked: []string{"authorization_code code", "refresh_token r1"},
		},
		"cursor": {
			api: &cursorURL,
			replies: map[string][]any{
				"/auth/poll":   {400, `{"accessToken":"` + cursor + `","refreshToken":"` + cursor + `"}`},
				"/oauth/token": {`{"access_token":"` + cursorNext + `"}`, `{"access_token":"","shouldLogout":true}`},
			},
			usage: `{"planUsage":{"totalPercentUsed":10}}`,
			url:   "https://cursor.com/loginDeepControl?challenge=", metric: "plan_percent_used",
			// The new token is the next refresh token.
			first: config.OAuthToken{AccessToken: cursor, RefreshToken: cursor}, second: config.OAuthToken{AccessToken: cursorNext, RefreshToken: cursorNext},
			asked: []string{"refresh_token " + cursor},
		},
	} {
		t.Run(provider, func(t *testing.T) {
			home := testutil.Home(t)
			var mu sync.Mutex
			var asked []string
			testutil.Set(t, tc.api, handle(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if q := r.URL.Query(); r.URL.Path == "/auth/poll" && (!uuid4.MatchString(q.Get("uuid")) || len(q.Get("verifier")) != 43) {
					t.Errorf("polled with %v", q)
				}
				if r.URL.Path == "/oauth/token" {
					body, _ := io.ReadAll(r.Body)
					fields, _ := url.ParseQuery(string(body))
					get := fields.Get
					if sent := map[string]string{}; json.Unmarshal(body, &sent) == nil {
						get = func(key string) string { return sent[key] }
					}
					asked = append(asked, get("grant_type")+" "+get("code")+get("refresh_token"))
				}
				left := tc.replies[r.URL.Path]
				if len(left) == 0 {
					t.Errorf("one request too many: %s", r.URL.Path)
					return
				}
				tc.replies[r.URL.Path] = left[1:]
				answer(w, left[0])
			}))
			usage := handle(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+tc.second.AccessToken || provider == "codex" && r.Header.Get("ChatGPT-Account-Id") != "acct" {
					answer(w, 401)
					return
				}
				answer(w, tc.usage)
			})
			// The CLI's own login must be left alone.
			file := testutil.Write(t, `{"accessToken":"cli","tokens":{"access_token":"cli","refresh_token":"cli-refresh"}}`, home, "cli", "auth.json")
			acct := core.AccountConfig{ID: provider + "-work", Provider: provider, ConfigDir: filepath.Dir(file), AuthFile: file, BaseURL: usage}
			p, _ := Get(provider)
			saved := func(want config.OAuthToken) {
				t.Helper()
				creds, err := config.LoadCredentials()
				got := creds.OAuth[acct.ID]
				if (got.ExpiresAt == "") != (want.AccessToken == "") {
					t.Errorf("expires at %q", got.ExpiresAt)
				}
				if got.ExpiresAt = ""; err != nil || got != want {
					t.Errorf("saved %+v, %v; want %+v", got, err, want)
				}
			}

			login, err := StartWebLogin(t.Context(), acct)
			if err != nil || login.Code != tc.code || !strings.HasPrefix(login.URL, tc.url) {
				t.Fatalf("login = %+v, %v", login, err)
			}
			if err := login.Wait(t.Context()); err == nil {
				t.Error("signed in though it was refused")
			}
			saved(config.OAuthToken{})
			if err := login.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
			saved(tc.first)

			// Concurrent polls renew the token once.
			var wg sync.WaitGroup
			for range 5 {
				wg.Go(func() {
					snap, err := p.Fetch(t.Context(), acct, core.UsageSnapshot{})
					check(t, snap, err, core.StatusOK, map[string]float64{tc.metric: 90}, "")
				})
			}
			wg.Wait()
			saved(tc.second)
			if !slices.Equal(asked, tc.asked) {
				t.Errorf("asked %q, want %q", asked, tc.asked)
			}
			if got, err := os.ReadFile(file); err != nil || !strings.Contains(string(got), "cli-refresh") {
				t.Errorf("CLI login changed: %s, %v", got, err)
			}

			tc.first.ExpiresAt = time.Now().Format(time.RFC3339)
			_ = config.SaveOAuthToken(acct.ID, tc.first)
			snap, err := p.Fetch(t.Context(), acct, core.UsageSnapshot{})
			check(t, snap, err, core.StatusAuth, nil, "agentusage login "+acct.ID)
		})
	}
}

func TestWebLoginEndsWithItsContext(t *testing.T) {
	testutil.Set(t, &cursorURL, handle(t, func(w http.ResponseWriter, _ *http.Request) { answer(w, 404) }))
	login, _ := StartWebLogin(t.Context(), core.AccountConfig{Provider: "cursor"})
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := login.Wait(ctx); err == nil {
		t.Error("signed in without approval")
	}
	if _, err := StartWebLogin(t.Context(), core.AccountConfig{Provider: "gone"}); err == nil {
		t.Error("signed in to an unknown provider")
	}
}

func TestRetryAfter(t *testing.T) {
	for header, want := range map[string]time.Duration{"": 0, "soon": 0, "90": 90 * time.Second} {
		if got := retryAfter(header); got != want {
			t.Errorf("%q = %s", header, got)
		}
	}
	if got := retryAfter(time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)); got < 59*time.Minute || got > time.Hour {
		t.Errorf("a date = %s", got)
	}
}

func TestPollLogin(t *testing.T) {
	pending := []error{
		&httpError{http.StatusNotFound, "", 0},
		&httpError{http.StatusTooManyRequests, "", 0},
		&url.Error{Op: "Get", URL: "https://example", Err: io.EOF},
		nil,
	}
	for name, tc := range map[string]struct {
		replies []error
		ok      bool
	}{
		"waits through 404, 429 and a network error": {pending, true},
		"401 ends it": {[]error{&httpError{http.StatusUnauthorized, "no", 0}}, false},
		"400 ends it": {[]error{&httpError{http.StatusBadRequest, "no", 0}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			i := 0
			err := pollLogin(t.Context(), time.Millisecond, func() error {
				e := tc.replies[i]
				i++
				return e
			})
			if (err == nil) != tc.ok {
				t.Errorf("err = %v", err)
			}
			if i != len(tc.replies) {
				t.Errorf("asked %d times, want %d", i, len(tc.replies))
			}
		})
	}
}

func TestCLISignInIsNotRefreshed(t *testing.T) {
	home := testutil.Home(t)
	tokens := 0
	testutil.Set(t, &codexAuthURL, handle(t, func(http.ResponseWriter, *http.Request) { t.Error("token endpoint") }))
	testutil.Set(t, &cursorURL, handle(t, func(http.ResponseWriter, *http.Request) { t.Error("token endpoint") }))
	file := testutil.Write(t, `{"accessToken":"cli","refreshToken":"cli-refresh","tokens":{"access_token":"cli","refresh_token":"cli-refresh","account_id":"acct"}}`, home, "cli", "auth.json")
	before, _ := os.ReadFile(file)
	usage := handle(t, func(w http.ResponseWriter, r *http.Request) {
		tokens++
		if r.Header.Get("Authorization") != "Bearer cli" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		answer(w, 401)
	})

	codex := core.AccountConfig{ID: "codex-work", Provider: "codex", ConfigDir: filepath.Dir(file), AuthFile: file, BaseURL: usage}
	snap, err := fetchCodex(t.Context(), codex, core.UsageSnapshot{})
	check(t, snap, err, core.StatusAuth, nil, "agentusage login codex-work")

	cursor := core.AccountConfig{ID: "cursor-work", Provider: "cursor", ConfigDir: filepath.Join(home, ".cursor"), AuthFile: file, BaseURL: usage}
	snap, err = fetchCursor(t.Context(), cursor, core.UsageSnapshot{})
	check(t, snap, err, core.StatusAuth, nil, "Re-Auth")

	if tokens != 2 {
		t.Errorf("usage called %d times", tokens)
	}
	if got, _ := os.ReadFile(file); string(got) != string(before) {
		t.Errorf("CLI login changed: %s", got)
	}
}

func TestAntigravityLogin(t *testing.T) {
	home := testutil.Home(t)
	found := "AGY_REAL_BIN=" + testutil.Write(t, "", home, "bin", "agy-real")
	box := filepath.Join(home, ".agy-containers", "work")
	for own, set := range map[string]bool{"": true, "/custom/agy-real": false} { // the user's own stays
		t.Setenv("AGY_REAL_BIN", own)
		spec, err := AntigravityLogin(core.AccountConfig{ConfigDir: filepath.Join(box, ".gemini", "antigravity-cli")})
		if err != nil || !slices.Contains(spec.Env, "HOME="+box) || slices.Contains(spec.Env, found) != set {
			t.Errorf("AGY_REAL_BIN=%s: env = %v, %v", own, spec.Env, err)
		}
		if !slices.Contains(spec.Env, "AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1") || !slices.Contains(spec.Env, "AGY_CLI_DISABLE_AUTO_UPDATE=true") {
			t.Errorf("file-token env = %v", spec.Env)
		}
	}
	if _, err := AntigravityLogin(core.AccountConfig{ID: "x", ConfigDir: "/elsewhere"}); err == nil || !strings.Contains(err.Error(), "can't tell") {
		t.Errorf("unknown folder: %v", err)
	}
}
