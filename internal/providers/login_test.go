package providers

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

// jwt returns a token that expires after a duration, with other claims.
func jwt(name string, expires time.Duration, claims string) string {
	payload := fmt.Sprintf(`{"name":%q,"exp":%d%s}`, name, time.Now().Add(expires).Unix(), claims)
	return "x." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".x"
}

func stored(t *testing.T, id string) config.OAuthToken {
	t.Helper()
	creds, err := config.LoadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	return creds.OAuth[id]
}

func TestCodexLoginAndRenewal(t *testing.T) {
	newHome(t)
	const account = `,"https://api.openai.com/auth":{"chatgpt_account_id":"acct"}`
	first, second := jwt("first", time.Minute, account), jwt("second", time.Hour, account)
	polls, refusal := 0, ""
	var mu sync.Mutex
	var asked []string
	set(t, &codexAuthURL, handle(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/api/accounts/deviceauth/usercode":
			answer(w, `{"device_auth_id":"id","user_code":"ABCD-12345","interval":"0.01"}`)
		case "/api/accounts/deviceauth/token":
			if polls++; polls < 3 {
				answer(w, []any{403, 503}[polls-1])
				return
			}
			answer(w, `{"authorization_code":"code","code_verifier":"v"}`)
		case "/oauth/token":
			_ = r.ParseForm()
			asked = append(asked, r.Form.Get("grant_type")+" "+r.Form.Get("code")+r.Form.Get("refresh_token"))
			if refusal != "" {
				w.WriteHeader(http.StatusUnauthorized)
				io.WriteString(w, refusal)
			} else if r.Form.Get("code") != "" {
				answer(w, `{"access_token":"`+first+`","refresh_token":"r1"}`)
			} else {
				answer(w, `{"access_token":"`+second+`","refresh_token":"r2"}`)
			}
		}
	}))
	usage := handle(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+second || r.Header.Get("ChatGPT-Account-Id") != "acct" {
			answer(w, 401)
			return
		}
		answer(w, `{"rate_limit":{"primary_window":{"used_percent":10}}}`)
	})
	// The CLI's own login must be left alone.
	dir := t.TempDir()
	file := write(t, `{"tokens":{"access_token":"cli","refresh_token":"cli-refresh"}}`, dir, "auth.json")
	acct := core.AccountConfig{ID: "codex-work", Provider: "codex", ConfigDir: dir, AuthFile: file, BaseURL: usage}

	login, err := StartWebLogin(t.Context(), acct)
	if err != nil || login.Code != "ABCD-12345" || login.URL != "https://auth.openai.com/codex/device" {
		t.Fatalf("login = %+v, %v", login, err)
	}
	if err := login.Wait(t.Context()); err != nil || stored(t, acct.ID).AccessToken != first || stored(t, acct.ID).ExpiresAt == "" {
		t.Fatalf("saved %+v, %v", stored(t, acct.ID), err)
	}

	// Concurrent polls renew the token once.
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if snap, err := fetchCodex(t.Context(), acct, core.UsageSnapshot{}); err != nil || snap.Metrics["rate_limit_primary"].Left() != 90 {
				t.Errorf("%+v, %v", snap, err)
			}
		})
	}
	wg.Wait()
	if want := []string{"authorization_code code", "refresh_token r1"}; !slices.Equal(asked, want) || stored(t, acct.ID).RefreshToken != "r2" {
		t.Errorf("asked %q, saved %+v", asked, stored(t, acct.ID))
	}

	refusal = `{"error":{"code":"refresh_token_reused"}}`
	_ = config.SaveOAuthToken(acct.ID, config.OAuthToken{AccessToken: first, RefreshToken: "r1", ExpiresAt: time.Now().Format(time.RFC3339)})
	if snap, err := fetchCodex(t.Context(), acct, core.UsageSnapshot{}); err == nil || snap.Status != core.StatusAuth {
		t.Errorf("revoked: %q, %v", snap.Status, err)
	}
}

func TestCursorLoginAndRenewal(t *testing.T) {
	newHome(t)
	day := 24 * time.Hour
	first, second := jwt("first", 3*day, ""), jwt("second", 60*day, "")
	approved, logout, renewals := false, false, 0
	uuid := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	set(t, &cursorURL, handle(t, func(w http.ResponseWriter, r *http.Request) {
		switch filepath.Base(r.URL.Path) {
		case "poll":
			if !uuid.MatchString(r.URL.Query().Get("uuid")) || len(r.URL.Query().Get("verifier")) != 43 || !approved {
				answer(w, 400)
				return
			}
			answer(w, `{"accessToken":"`+first+`","refreshToken":"`+first+`"}`)
		case "token":
			renewals++
			if logout {
				answer(w, `{"access_token":"","shouldLogout":true}`)
				return
			}
			answer(w, `{"access_token":"`+second+`"}`)
		default:
			if r.Header.Get("Authorization") != "Bearer "+second {
				answer(w, 401)
				return
			}
			answer(w, `{"planUsage":{"totalPercentUsed":10}}`)
		}
	}))
	acct := core.AccountConfig{ID: "cursor-work", Provider: "cursor", ConfigDir: "/nowhere/.cursor"}
	login, err := StartWebLogin(t.Context(), acct)
	if err != nil || !strings.HasPrefix(login.URL, "https://cursor.com/loginDeepControl?challenge=") {
		t.Fatalf("login = %+v, %v", login, err)
	}
	if err := login.Wait(t.Context()); err == nil || stored(t, acct.ID).AccessToken != "" {
		t.Errorf("a refused sign-in: %v", err)
	}
	approved = true
	if err := login.Wait(t.Context()); err != nil || stored(t, acct.ID).RefreshToken != first {
		t.Fatalf("saved %+v, %v", stored(t, acct.ID), err)
	}

	// It is renewed a week early, and the new token is the next refresh token.
	for range 2 {
		if snap, err := fetchCursor(t.Context(), acct, core.UsageSnapshot{}); err != nil || snap.Metrics["plan_percent_used"].Left() != 90 {
			t.Errorf("%+v, %v", snap, err)
		}
	}
	if renewals != 1 || stored(t, acct.ID).RefreshToken != second {
		t.Errorf("%d renewals, saved %+v", renewals, stored(t, acct.ID))
	}

	logout = true
	_ = config.SaveOAuthToken(acct.ID, config.OAuthToken{AccessToken: first, RefreshToken: first})
	if snap, err := fetchCursor(t.Context(), acct, core.UsageSnapshot{}); err == nil || snap.Status != core.StatusAuth {
		t.Errorf("session ended by Cursor: %q, %v", snap.Status, err)
	}
}

func TestWebLoginEndsWithItsContext(t *testing.T) {
	set(t, &cursorURL, handle(t, func(w http.ResponseWriter, _ *http.Request) { answer(w, 404) }))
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

func TestAntigravityLoginSetsRealBin(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	real := write(t, "#!/bin/sh\n", bin, "agy-real")
	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", bin)
	t.Setenv("AGY_REAL_BIN", "")
	boxHome := filepath.Join(home, ".agy-containers", "work")
	acct := core.AccountConfig{ID: "antigravity-work", ConfigDir: filepath.Join(boxHome, ".gemini", "antigravity-cli")}
	spec, err := AntigravityLogin(acct)
	if err != nil || !slices.Contains(spec.Env, "HOME="+boxHome) || !slices.Contains(spec.Env, "AGY_REAL_BIN="+real) {
		t.Fatalf("env = %v, %v", spec.Env, err)
	}
	// An AGY_REAL_BIN of the user's own stays.
	t.Setenv("AGY_REAL_BIN", "/custom/agy-real")
	if spec, err = AntigravityLogin(acct); err != nil || slices.Contains(spec.Env, "AGY_REAL_BIN="+real) {
		t.Fatalf("env = %v, %v", spec.Env, err)
	}
	if _, err := AntigravityLogin(core.AccountConfig{ID: "x", ConfigDir: "/elsewhere"}); err == nil || !strings.Contains(err.Error(), "can't tell") {
		t.Errorf("unknown folder: %v", err)
	}
}
