package providers

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

// TestMain keeps the tests away from the real sign-ins and CLIs.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "agentusage-test-")
	if err != nil {
		panic(err)
	}
	for _, key := range []string{"CODEX_CONFIG_DIR", "CURSOR_CONFIG_DIR", "ANTIGRAVITY_CONFIG_DIR", "ANTIGRAVITY_CLIENT_ID", "ANTIGRAVITY_CLIENT_SECRET"} {
		os.Unsetenv(key)
	}
	for key, value := range map[string]string{"HOME": dir, "XDG_STATE_HOME": dir, "PATH": "", "AGENTUSAGE_DETECT_BIN_DIRS": ""} {
		os.Setenv(key, value)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func newHome(t *testing.T) string {
	home := t.TempDir()
	t.Setenv("HOME", home)
	return home
}

func write(t *testing.T, content string, path ...string) string {
	t.Helper()
	file := filepath.Join(path...)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}
	return file
}

func set[T any](t *testing.T, variable *T, value T) {
	old := *variable
	*variable = value
	t.Cleanup(func() { *variable = old })
}

func handle(t *testing.T, h http.HandlerFunc) string {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

// answer replies with a JSON text, or fails with a status code.
func answer(w http.ResponseWriter, reply any) {
	if status, ok := reply.(int); ok {
		http.Error(w, "SECRET", status)
		return
	}
	io.WriteString(w, cmp.Or(reply.(string), "{}"))
}

// check compares a reading with the expected status and percentages left.
func check(t *testing.T, snap core.UsageSnapshot, status core.Status, want map[string]float64) {
	t.Helper()
	got := map[string]float64{}
	for key, m := range snap.Metrics {
		got[key] = m.Left()
	}
	if snap.Status != status || !maps.EqualFunc(got, want, func(a, b float64) bool { return a-b < 0.01 && b-a < 0.01 }) {
		t.Errorf("got %q (%s) %v\nwant %q %v", snap.Status, snap.Message, got, status, want)
	}
}

func TestAntigravityQuota(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	bucket := func(id string, left float64, reset time.Duration) string {
		return fmt.Sprintf(`{"bucketId":%q,"remainingFraction":%v,"resetTime":%q}`, id, left, now.Add(reset).Format(time.RFC3339))
	}
	summary := func(buckets ...string) string {
		return `{"groups":[{"buckets":[` + strings.Join(buckets, ",") + `]}]}`
	}
	models := func(left float64, reset time.Duration) string {
		return fmt.Sprintf(`{"models":{"Gemini-pro":{"quotaInfo":{"remainingFraction":%v,"resetTime":%q}},
			"gemini-flash":{"quotaInfo":{"remainingFraction":1,"resetTime":%[2]q}},"claude":{"quotaInfo":{"remainingFraction":0,"resetTime":%[2]q}}}}`,
			left, now.Add(reset).Format(time.RFC3339))
	}
	for name, tc := range map[string]struct {
		summary, models any
		status          core.Status
		left            map[string]float64
	}{
		"the healthier pool decides": {
			summary(bucket("gemini-5h", 0.5, time.Hour), bucket("gemini-weekly", 0.8, 50*time.Hour), bucket("3p-5h", 0, time.Hour), bucket("3p-weekly", 0.4, 50*time.Hour)), "",
			core.StatusOK, map[string]float64{"quota": 50, "quota_gemini_5h": 50, "quota_gemini_weekly": 80,
				"quota_3p_5h": 0, "quota_claude_5h": 0, "quota_3p_weekly": 40, "quota_claude_weekly": 40},
		},
		"both pools nearly used up": {
			summary(bucket("gemini-5h", 0.1, time.Hour), bucket("3p-5h", 0.05, time.Hour)), "",
			core.StatusNearLimit, map[string]float64{"quota": 10, "quota_gemini_5h": 10, "quota_3p_5h": 5, "quota_claude_5h": 5},
		},
		"a used-up weekly limit disables the 5h one": {
			summary(bucket("gemini-weekly", 0, 50*time.Hour), `{"bucketId":"gemini-5h","remainingFraction":1,"disabled":true}`), "",
			core.StatusLimited, map[string]float64{"quota": 0, "quota_gemini_weekly": 0, "quota_gemini_5h": 0},
		},
		"a passed reset": {
			summary(bucket("gemini-5h", 0.1, -time.Minute)), "",
			core.StatusOK, map[string]float64{"quota": 100, "quota_gemini_5h": 100},
		},
		"forbidden summary, models at the 5h limit":     {403, models(0.3, 4*time.Hour), core.StatusOK, map[string]float64{"quota": 30, "quota_gemini_5h": 30}},
		"forbidden summary, models at the weekly limit": {403, models(0.3, 48*time.Hour), core.StatusOK, map[string]float64{"quota": 30, "quota_gemini_weekly": 30, "quota_gemini_5h": 100}},
		"the summary wins over the models":              {summary(bucket("gemini-5h", 0.6, time.Hour)), models(0.3, time.Hour), core.StatusOK, map[string]float64{"quota": 60, "quota_gemini_5h": 60}},
		"forbidden everything":                          {403, 403, core.StatusAuth, nil},
		// Summary 403 is normal for Gemini-only accounts; a models outage must
		// not look like a signed-out account (engine would wipe last-good quotas).
		"forbidden summary, models outage": {403, 500, "", nil},
		"unauthorized":                     {401, "", core.StatusAuth, nil},
		"rate limited":                     {429, "", core.StatusLimited, nil},
		"outage":                           {500, "", "", nil},
		"no buckets":                       {"", "", "", nil},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, `{"token":{"access_token":"a","refresh_token":"r"}}`, dir, "antigravity-oauth-token")
			t.Setenv("ANTIGRAVITY_CLIENT_ID", "id")
			t.Setenv("ANTIGRAVITY_CLIENT_SECRET", "secret")
			set(t, &googleTokenURL, handle(t, func(w http.ResponseWriter, _ *http.Request) { answer(w, `{"access_token":"b"}`) }))
			api := handle(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Aicode-Account-Track") != "consumer" || r.UserAgent() != antigravityUserAgent {
					t.Errorf("headers = %v", r.Header)
				}
				answer(w, map[string]any{"/v1:retrieveUserQuotaSummary": tc.summary, "/v1:fetchAvailableModels": tc.models}[r.URL.Path])
			})
			acct := core.AccountConfig{ID: "a", Provider: "antigravity", ConfigDir: dir, BaseURL: api + "/v1"}
			snap, err := fetchAntigravity(t.Context(), acct, core.UsageSnapshot{})
			check(t, snap, tc.status, tc.left)
			if (err != nil) != (tc.left == nil) || err != nil && strings.Contains(err.Error(), "SECRET") {
				t.Errorf("error = %v", err)
			}
		})
	}
}

func TestAntigravityRemembersWeeklyReset(t *testing.T) {
	dir, reset := t.TempDir(), time.Now().Add(48*time.Hour)
	write(t, `{"access_token":"a"}`, dir, "antigravity-oauth-token") // the older, flat file
	api := handle(t, func(w http.ResponseWriter, _ *http.Request) {
		answer(w, `{"groups":[{"buckets":[{"bucketId":"gemini-weekly","remainingFraction":0.5}]}]}`)
	})
	last := core.UsageSnapshot{Resets: map[string]time.Time{"quota_gemini_weekly": reset}}
	snap, err := fetchAntigravity(t.Context(), core.AccountConfig{ConfigDir: dir, BaseURL: api + "/v1"}, last)
	if err != nil || !snap.Resets["quota_gemini_weekly"].Equal(reset) {
		t.Fatalf("resets = %v, error = %v", snap.Resets, err)
	}
}

func TestAntigravityTokenRenewal(t *testing.T) {
	const idA, idB = "123456789012-aaaa" + clientIDSuffix, "1234567890123-bbbb" + clientIDSuffix
	secretA, secretB := "GOCSPX-"+strings.Repeat("A", 28), "GOCSPX-"+strings.Repeat("B", 28)
	// The clients are found in the agy binary, also across a block boundary.
	// It must not be run.
	bin, marker := t.TempDir(), filepath.Join(t.TempDir(), "ran")
	binary := "#!/bin/sh\necho > " + marker + "\nexit\n\x00" + idA + "\x00" + secretA + "trailing"
	write(t, binary+strings.Repeat("\x00", 1<<20-len(binary)-30)+idB+"\x00"+secretB, bin, "agy")
	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", bin)
	if got := oauthClients(); !slices.Equal(got, []oauthClient{{idA, secretA}, {idA, secretB}, {idB, secretA}, {idB, secretB}}) {
		t.Fatalf("clients = %q", got)
	}

	var renewals atomic.Int32
	fail := 0
	set(t, &googleTokenURL, handle(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		renewals.Add(1)
		switch {
		case fail != 0:
			answer(w, fail)
		case r.Form.Get("client_id") != idB || r.Form.Get("client_secret") != secretB:
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"error":"invalid_client"}`)
		case r.Form.Get("refresh_token") != "refresh":
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":"invalid_grant"}`)
		default:
			answer(w, `{"access_token":"new","expires_in":3600}`)
		}
	}))
	api := handle(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer new" {
			answer(w, 401)
			return
		}
		answer(w, `{"groups":[{"buckets":[{"bucketId":"gemini-5h","remainingFraction":0.5}]}]}`)
	})
	acct := core.AccountConfig{ConfigDir: t.TempDir(), BaseURL: api + "/v1"}
	signIn := func(expiry time.Duration, refresh string) string {
		return write(t, fmt.Sprintf(`{"auth_method":"keep","Token":{"access_token":"old","refresh_token":%q,"extra":"keep","expiry":%q}}`,
			refresh, time.Now().Add(expiry).Format(time.RFC3339)), acct.ConfigDir, "antigravity-oauth-token-unified")
	}
	write(t, `{"token":{"access_token":"ignored"}}`, acct.ConfigDir, "antigravity-oauth-token")

	// Concurrent polls renew once, whether the token expired or was refused.
	for _, expiry := range []time.Duration{-time.Hour, time.Hour} {
		file := signIn(expiry, "refresh")
		renewals.Store(0)
		var wg sync.WaitGroup
		for range 5 {
			wg.Go(func() {
				snap, err := fetchAntigravity(context.Background(), acct, core.UsageSnapshot{})
				check(t, snap, core.StatusOK, map[string]float64{"quota": 50, "quota_gemini_5h": 50})
				if err != nil || expiry < 0 && renewals.Load() != 4 {
					t.Errorf("error = %v after %d renewals", err, renewals.Load())
				}
			})
		}
		wg.Wait()
		var saved struct {
			AuthMethod string `json:"auth_method"`
			Token      map[string]string
		}
		if err := readJSON(file, &saved); err != nil || saved.AuthMethod != "keep" || saved.Token["extra"] != "keep" ||
			saved.Token["access_token"] != "new" || saved.Token["refresh_token"] != "refresh" || saved.Token["expiry"] < time.Now().Format(time.RFC3339) {
			t.Errorf("saved %+v, %v", saved, err)
		}
		if info, _ := os.Stat(file); info.Mode().Perm() != 0o600 {
			t.Errorf("mode = %v", info.Mode())
		}
	}

	// The client that worked is tried first next time.
	signIn(-time.Hour, "refresh")
	renewals.Store(0)
	snap, err := fetchAntigravity(t.Context(), acct, core.UsageSnapshot{Attributes: map[string]string{oauthClientAttr: "3"}})
	if err != nil || renewals.Load() != 1 || snap.Attributes[oauthClientAttr] != "3" {
		t.Errorf("error = %v, %d renewals, attributes = %v", err, renewals.Load(), snap.Attributes)
	}

	signIn(-time.Hour, "revoked")
	snap, err = fetchAntigravity(t.Context(), acct, core.UsageSnapshot{})
	if check(t, snap, core.StatusAuth, nil); err == nil || !strings.Contains(err.Error(), "invalid_grant") {
		t.Errorf("error = %v", err)
	}
	fail = 500
	snap, err = fetchAntigravity(t.Context(), acct, core.UsageSnapshot{})
	if check(t, snap, "", nil); httpStatus(err) != 500 || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("error = %v", err)
	}
	if core.FileExists(marker) {
		t.Error("agy was run")
	}

	// A cancelled poll must still save a rotated refresh token.
	var served atomic.Bool
	set(t, &googleTokenURL, handle(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("refresh_token") != "once" {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		served.Store(true)
		answer(w, `{"access_token":"kept","refresh_token":"next","expires_in":3600}`)
	}))
	file := signIn(-time.Hour, "once")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	snap = core.NewUsageSnapshot("antigravity", "a")
	if _, err := antigravityToken(ctx, acct, &snap, false); err != nil {
		t.Fatalf("renew under cancelled ctx: %v", err)
	}
	saved, err := readGoogleToken(file)
	if err != nil || !served.Load() || saved.AccessToken != "kept" || saved.RefreshToken != "next" {
		t.Fatalf("saved %+v after cancel (served=%v): %v", saved, served.Load(), err)
	}

	// Without expires_in, a past expiry must still be replaced so we don't
	// refresh on every poll.
	renewals.Store(0)
	set(t, &googleTokenURL, handle(t, func(w http.ResponseWriter, _ *http.Request) {
		renewals.Add(1)
		answer(w, `{"access_token":"fresh"}`)
	}))
	file = signIn(-time.Hour, "refresh")
	for range 3 {
		snap = core.NewUsageSnapshot("antigravity", "a")
		if _, err := antigravityToken(context.Background(), acct, &snap, false); err != nil {
			t.Fatal(err)
		}
	}
	saved, err = readGoogleToken(file)
	if err != nil || renewals.Load() != 1 || saved.AccessToken != "fresh" || saved.Expiry < time.Now().Format(time.RFC3339) {
		t.Fatalf("after bare access_token: renewals=%d saved=%+v err=%v", renewals.Load(), saved, err)
	}
}

// claudeAPI serves the usage and token endpoints. Each access token gets its
// reply, and a renewal answers with renewal.
func claudeAPI(t *testing.T, usage map[string]any, renewal func() any) (asked *[]string) {
	asked = &[]string{}
	set(t, &claudeUsageURL, handle(t, func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		*asked = append(*asked, token)
		if r.Header.Get("anthropic-beta") == "" {
			t.Error("no anthropic-beta header")
		}
		answer(w, cmp.Or(usage[token], any(401)))
	}))
	set(t, &claudeTokenURL, handle(t, func(w http.ResponseWriter, r *http.Request) {
		var fields map[string]string
		_ = json.NewDecoder(r.Body).Decode(&fields)
		*asked = append(*asked, fields["grant_type"]+" "+fields["refresh_token"]+fields["code"])
		reply := renewal()
		if text, ok := reply.(string); ok && strings.Contains(text, "error") {
			w.WriteHeader(http.StatusBadRequest)
		}
		answer(w, reply)
	}))
	return asked
}

func TestClaudeUsage(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	usage := fmt.Sprintf(`{"five_hour":{"utilization":30,"resets_at":%q},"seven_day":{"utilization":80.5,"resets_at":null},"seven_day_opus":null}`, now.Add(time.Hour).Format(time.RFC3339))
	read := map[string]float64{"usage_five_hour": 70, "usage_seven_day": 19.5}
	inAnHour, anHourAgo := now.Add(time.Hour), now.Add(-time.Hour)
	const signIn = "agentusage login claude"
	for name, tc := range map[string]struct {
		own     *config.OAuthToken // agentusage's sign-in
		cli     time.Time          // when the CLI's token expires
		usage   map[string]any
		renewal any
		pinned  string

		left    map[string]float64
		message string
		asked   []string
	}{
		"own sign-in": {
			own: &config.OAuthToken{AccessToken: "own", ExpiresAt: inAnHour.Format(time.RFC3339)}, cli: inAnHour, usage: map[string]any{"own": usage},
			left: read, asked: []string{"own"},
		},
		"own sign-in about to expire": {
			own:   &config.OAuthToken{AccessToken: "own", RefreshToken: "r", ExpiresAt: now.Add(time.Minute).Format(time.RFC3339)},
			usage: map[string]any{"renewed": usage}, renewal: `{"access_token":"renewed","expires_in":3600}`,
			left: read, asked: []string{"refresh_token r", "renewed"},
		},
		"own sign-in refused once": {
			own:   &config.OAuthToken{AccessToken: "own", RefreshToken: "r"},
			usage: map[string]any{"renewed": usage}, renewal: `{"access_token":"renewed"}`,
			left: read, asked: []string{"own", "refresh_token r", "renewed"},
		},
		"own sign-in revoked": {
			own:     &config.OAuthToken{AccessToken: "own", RefreshToken: "r"},
			renewal: `{"error":{"type":"invalid_grant"}}`, message: signIn, asked: []string{"own", "refresh_token r"},
		},
		"own sign-in can't be renewed right now": {
			own:     &config.OAuthToken{AccessToken: "own", RefreshToken: "r"},
			renewal: 503, message: "Claude Code CLI", asked: []string{"own", "refresh_token r"},
		},
		"the CLI's token":          {cli: inAnHour, usage: map[string]any{"cli": usage}, left: read, asked: []string{"cli"}},
		"the CLI renews its token": {cli: anHourAgo, usage: map[string]any{"cli-renewed": usage}, left: read, asked: []string{"cli-renewed"}},
		"the CLI's token refused":  {cli: inAnHour, usage: map[string]any{"cli-renewed": usage}, left: read, asked: []string{"cli", "cli-renewed"}},
		"no sign-in at all":        {message: signIn},
		"a source that worked is used alone": {
			own: &config.OAuthToken{AccessToken: "own"}, cli: inAnHour, usage: map[string]any{"cli": usage}, pinned: "oauth",
			left: read, asked: []string{"cli"},
		},
		"rate limited": {own: &config.OAuthToken{AccessToken: "own"}, cli: inAnHour, usage: map[string]any{"own": 429, "cli": usage}, message: "Claude Code CLI", asked: []string{"own"}},
	} {
		t.Run(name, func(t *testing.T) {
			home := newHome(t)
			write(t, `{"oauthAccount":{"organizationUuid":"org","organizationType":"claude_max"}}`, home, ".claude.json")
			if tc.own != nil {
				if err := config.SaveOAuthToken(ClaudeSignIn, *tc.own); err != nil {
					t.Fatal(err)
				}
			}
			if !tc.cli.IsZero() {
				file := write(t, fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"cli","expiresAt":%d}}`, tc.cli.UnixMilli()), home, ".claude", ".credentials.json")
				write(t, "#!/bin/sh\n[ \"$*\" = 'auth status' ] && echo '{\"claudeAiOauth\":{\"accessToken\":\"cli-renewed\"}}' > "+file, home, "bin", "claude")
				t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", filepath.Join(home, "bin"))
			}
			asked := claudeAPI(t, tc.usage, func() any { return tc.renewal })
			last := core.UsageSnapshot{Attributes: map[string]string{"quota_source": tc.pinned}}
			snap, err := fetchClaude(t.Context(), core.AccountConfig{Provider: "claude_code"}, last)
			check(t, snap, core.StatusOK, tc.left)
			if (err == nil) != (tc.left != nil) || err != nil && snap.Attributes["quota_source"] != "" {
				t.Errorf("error = %v, attributes = %v", err, snap.Attributes)
			}
			if !strings.Contains(snap.Message, tc.message) || tc.message != signIn && strings.Contains(snap.Message, signIn) {
				t.Errorf("message = %q", snap.Message)
			}
			if !slices.Equal(*asked, tc.asked) || snap.Attributes["plan_type"] != "max" {
				t.Errorf("asked %q, want %q; attributes = %v", *asked, tc.asked, snap.Attributes)
			}
			if tc.left != nil && !snap.Resets["usage_five_hour"].Equal(inAnHour) {
				t.Errorf("resets = %v", snap.Resets)
			}
			if tc.renewal != nil && tc.left != nil {
				if creds, _ := config.LoadCredentials(); creds.OAuth[ClaudeSignIn].AccessToken != "renewed" || creds.OAuth[ClaudeSignIn].RefreshToken != "r" {
					t.Errorf("saved sign-in = %+v", creds.OAuth)
				}
			}
		})
	}

	// Without a network no other source would fare better.
	home := newHome(t)
	write(t, `{"oauthAccount":{"organizationUuid":"org"}}`, home, ".claude.json")
	_ = config.SaveOAuthToken(ClaudeSignIn, config.OAuthToken{AccessToken: "own"})
	set(t, &claudeUsageURL, "http://127.0.0.1:1")
	if _, err := fetchClaude(t.Context(), core.AccountConfig{}, core.UsageSnapshot{}); err == nil || strings.Contains(err.Error(), "\noauth:") {
		t.Errorf("error = %v", err)
	}
	newHome(t)
	if snap, err := fetchClaude(t.Context(), core.AccountConfig{}, core.UsageSnapshot{}); err == nil || snap.Status != "" {
		t.Errorf("without ~/.claude.json: %q, %v", snap.Status, err)
	}
}

func TestClaudePlan(t *testing.T) {
	for config, want := range map[string]string{
		`{"oauthAccount":{"organizationType":"claude_pro","billingType":"stripe_subscription"}}`: "pro",
		`{"oauthAccount":{"billingType":"stripe_subscription"},"hasAvailableSubscription":true}`: "subscription",
		`{"oauthAccount":{"billingType":"stripe"},"hasAvailableSubscription":true}`:              "pro",
		`{"hasAvailableSubscription":true}`:                                                      "subscription",
		`{"oauthAccount":{"billingType":"prepaid"}}`:                                             "",
	} {
		var who claudeAccount
		if err := json.Unmarshal([]byte(config), &who); err != nil || who.plan() != want {
			t.Errorf("plan of %s = %q, want %q", config, who.plan(), want)
		}
	}
}

func TestClaudeLogin(t *testing.T) {
	newHome(t)
	asked := claudeAPI(t, nil, func() any { return `{"access_token":"new","refresh_token":"r","expires_in":3600}` })
	login := NewClaudeLogin()
	if u, err := url.Parse(login.URL); err != nil || u.Query().Get("state") != login.state || u.Query().Get("code_challenge") == "" || u.Query().Get("scope") != claudeScope {
		t.Errorf("URL = %s, %v", login.URL, err)
	}
	for _, bad := range []string{"", " ", "#" + login.state, "code#other-state", claudeRedirectURI + "?state=" + login.state} {
		if _, err := login.Complete(t.Context(), bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if len(*asked) != 0 || ClaudeSignedIn() {
		t.Errorf("asked %q", *asked)
	}
	for _, good := range []string{"code#" + login.state, " code\n", claudeRedirectURI + "?code=code&state=" + login.state} {
		*asked = nil
		_ = config.DeleteOAuthToken(ClaudeSignIn)
		if _, err := login.Complete(t.Context(), good); err != nil || !slices.Equal(*asked, []string{"authorization_code code"}) || !ClaudeSignedIn() {
			t.Errorf("%q: %v, asked %q", good, err, *asked)
		}
	}
}

func TestCodexUsage(t *testing.T) {
	const window = `{"used_percent":%v,"limit_window_seconds":%d,"reset_at":1893456000}`
	limits := func(primary, secondary any) string {
		return fmt.Sprintf(`{"plan_type":"team","rate_limit":{"primary_window":`+window+`,"secondary_window":`+window+`}}`, primary, 18000, secondary, 604800)
	}
	session := `{"type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":20,"window_minutes":300},"individual_limit":{"limit":"$1,000.00","remainingPercent":"5"}}}}` + "\n"
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"https://api.openai.com/auth":{"chatgpt_plan_type":"pro"}}`))
	signedIn := `{"account_id":"acct","tokens":{"access_token":"token","id_token":"x.` + claims + `.x"}}`
	creditsReply := `{"rateLimits":{"planType":"business"},"rateLimitsByLimitId":{"codex":{"individualLimit":{"limit":200,"used":"50","resetsAt":1893456000}}}}`
	cliLimits := `{"rateLimits":{"planType":"plus","primary":{"usedPercent":3,"windowDurationMins":300,"resetsAt":1893456000},"secondary":{"usedPercent":33,"windowDurationMins":10080,"resetsAt":1893456000}}}`
	for name, tc := range map[string]struct {
		auth, session, cli string
		live               any
		box                string

		status  core.Status
		left    map[string]float64
		message string
		failed  bool
	}{
		"live": {auth: signedIn, live: limits(3, 33), session: session,
			status: core.StatusOK, left: map[string]float64{"rate_limit_primary": 97, "rate_limit_secondary": 67}},
		"near the limit": {auth: signedIn, live: limits(3, 92),
			status: core.StatusNearLimit, left: map[string]float64{"rate_limit_primary": 97, "rate_limit_secondary": 8}},
		"at the limit": {auth: signedIn, live: limits(100, 5),
			status: core.StatusLimited, left: map[string]float64{"rate_limit_primary": 0, "rate_limit_secondary": 95}},
		"other limits": {auth: signedIn, live: `{"rate_limit_status":{"code_review_rate_limit":{"primary":{"remaining_percent":40}},"additional_rate_limits":[
				{"limit_name":"Codex-Other","rate_limit":{"primary_window":{"used_percent":55}}},{"metered_feature":"codex","rate_limit":{"primary_window":{"used_percent":9}}}]}}`,
			status: core.StatusOK, left: map[string]float64{"rate_limit_code_review_primary": 40, "rate_limit_codex_other_primary": 45}},
		"live answer without limits hides those in the session": {auth: signedIn, live: `{}`, session: session, status: core.StatusOK},
		"credits from the CLI": {auth: signedIn, live: limits(3, 33), cli: creditsReply,
			status: core.StatusOK, left: map[string]float64{"rate_limit_primary": 97, "rate_limit_secondary": 67, "codex_credit_limit": 150, "codex_credit_percent_used": 75}},
		"live usage fails": {auth: signedIn, live: 500, session: session,
			status: core.StatusNearLimit, left: map[string]float64{"rate_limit_primary": 80, "codex_credit_limit": 50, "codex_credit_percent_used": 5}, message: "session"},
		"limits from the CLI": {auth: signedIn, live: 401, session: session, cli: cliLimits,
			status: core.StatusNearLimit, left: map[string]float64{"rate_limit_primary": 97, "rate_limit_secondary": 67, "codex_credit_limit": 50, "codex_credit_percent_used": 5}},
		"no limits from the CLI either": {auth: signedIn, live: 500, cli: `{"rateLimits":{"planType":"plus"}}`, failed: true},
		"signed out, with a session": {session: session, status: core.StatusNearLimit,
			left: map[string]float64{"rate_limit_primary": 80, "codex_credit_limit": 50, "codex_credit_percent_used": 5}},
		"signed out, before the first reply": {session: "{\"type\":\"session_meta\"}\n", status: core.StatusUnknown, message: "No Codex usage data found"},
		"rejected":                           {auth: signedIn, live: 401, status: core.StatusAuth, message: "`codex login`", failed: true},
		"rejected in a box":                  {auth: signedIn, live: 403, box: "work", status: core.StatusAuth, message: "`codex-box work`", failed: true},
		"box without a sign-in":              {box: "work", status: core.StatusAuth, message: "`codex-box work`"},
		"outage in a box":                    {auth: signedIn, live: 500, box: "work", failed: true},
		"nothing":                            {status: core.StatusUnknown, message: "No Codex usage data found"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			acct := core.AccountConfig{Provider: "codex", ConfigDir: dir, Box: tc.box, Binary: filepath.Join(dir, "codex")}
			if tc.auth != "" {
				write(t, tc.auth, dir, "auth.json")
			}
			if tc.session != "" {
				write(t, "not this one\n", dir, "sessions", "2025", "old.jsonl")
				_ = os.Chtimes(filepath.Join(dir, "sessions", "2025", "old.jsonl"), time.Time{}, time.Now().Add(-time.Hour))
				write(t, tc.session+strings.Repeat("{\"type\":\"padding\"}\n", 100_000), dir, "sessions", "2026", "new.jsonl")
			}
			if tc.cli != "" {
				write(t, "#!/bin/sh\n[ \"$CODEX_HOME\" = "+dir+" ] || exit 1\nread -r a; echo '{\"id\":1,\"result\":{}}'\nread -r b; read -r c\necho '{\"method\":\"x\"}'\necho '{\"id\":2,\"result\":"+tc.cli+"}'", acct.Binary)
			}
			api := handle(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/backend-api/wham/usage" || r.Header.Get("Authorization") != "Bearer token" || r.Header.Get("ChatGPT-Account-Id") != "acct" || r.UserAgent() != "codex-cli" {
					t.Errorf("%s %v", r.URL.Path, r.Header)
				}
				answer(w, tc.live)
			})
			write(t, "# comment\nchatgpt_base_url = \""+api+"/backend-api/\" # x\n", dir, "config.toml")
			snap, err := fetchCodex(t.Context(), acct, core.UsageSnapshot{})
			check(t, snap, tc.status, tc.left)
			if (err != nil) != tc.failed || !strings.Contains(snap.Message, tc.message) {
				t.Errorf("message = %q, error = %v", snap.Message, err)
			}
			if tc.auth != "" && snap.Attributes["plan_type"] != "pro" {
				t.Errorf("attributes = %v", snap.Attributes)
			}
			if m, ok := snap.Metrics["rate_limit_secondary"]; ok && (m.Window != "7d" || snap.Metrics["rate_limit_primary"].Window != "5h" || snap.Resets["rate_limit_secondary"].Unix() != 1893456000) {
				t.Errorf("windows = %+v, resets = %v", snap.Metrics, snap.Resets)
			}
		})
	}

	for base, want := range map[string]string{
		"":                               "https://chatgpt.com/backend-api/wham/usage",
		"https://chatgpt.com/":           "https://chatgpt.com/backend-api/wham/usage",
		"https://proxy.test/backend-api": "https://proxy.test/backend-api/wham/usage",
		"https://proxy.test":             "https://proxy.test/api/codex/usage",
	} {
		if got := codexUsageURL(core.AccountConfig{BaseURL: base}); got != want {
			t.Errorf("URL for %q = %s", base, got)
		}
	}
}

func TestCursorUsage(t *testing.T) {
	const signedIn = `{"authInfo":{"email":"me@example.com"}}`
	for name, tc := range map[string]struct {
		cli, auth    string
		period, plan any

		status  core.Status
		left    map[string]float64
		message string
	}{
		"usage": {signedIn, "token", `{"billingCycleEnd":"1893456000000","planUsage":{"totalPercentUsed":10,"autoPercentUsed":0,"apiPercentUsed":25.5}}`, `{"planInfo":{"planName":"Pro"}}`,
			core.StatusOK, map[string]float64{"plan_percent_used": 90, "plan_auto_percent_used": 100, "plan_api_percent_used": 74.5}, ""},
		"older answer": {signedIn, "token", `{"planPercentUsed":10,"planAutoPercentUsed":0}`, `{"planName":"Pro","billingCycleEnd":1893456000}`,
			core.StatusOK, map[string]float64{"plan_percent_used": 90}, ""},
		"used up": {"", "token", `{"billingCycleEnd":"2030-01-01T00:00:00Z","planUsage":{"totalPercentUsed":50,"apiPercentUsed":100}}`, `{"planName":"Pro"}`,
			core.StatusLimited, map[string]float64{"plan_percent_used": 50, "plan_api_percent_used": 0}, "Monthly usage"},
		"included usage used up": {signedIn, "token", `{"planUsage":{"totalPercentUsed":100,"autoPercentUsed":20}}`, `{"planName":"Pro","billingCycleEnd":1893456000}`,
			core.StatusOK, map[string]float64{"plan_percent_used": 0, "plan_auto_percent_used": 80}, ""},
		"session expired":         {signedIn, "token", 401, 401, core.StatusAuth, nil, "Re-Auth"},
		"outage":                  {signedIn, "token", 500, 500, "", nil, ""},
		"signed in, but no token": {signedIn, "", nil, nil, core.StatusOK, nil, ""},
		"signed out":              {"", "", nil, nil, core.StatusAuth, nil, "Not signed in"},
	} {
		t.Run(name, func(t *testing.T) {
			box := t.TempDir()
			write(t, cmp.Or(tc.cli, "{}"), box, ".cursor", "cli-config.json")
			write(t, `{"accessToken":"`+tc.auth+`"}`, box, ".config", "cursor", "auth.json")
			api := handle(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer token" || r.Header.Get("Connect-Protocol-Version") != "1" {
					t.Errorf("%s %v", r.Method, r.Header)
				}
				answer(w, map[string]any{"GetCurrentPeriodUsage": tc.period, "GetPlanInfo": tc.plan}[filepath.Base(r.URL.Path)])
			})
			snap, err := fetchCursor(t.Context(), core.AccountConfig{ConfigDir: filepath.Join(box, ".cursor"), BaseURL: api}, core.UsageSnapshot{})
			check(t, snap, tc.status, tc.left)
			if _, fails := tc.period.(int); (err != nil) != fails || !strings.Contains(snap.Message, tc.message) {
				t.Errorf("message = %q, error = %v", snap.Message, err)
			}
			if tc.left != nil && (snap.Attributes["plan_tier"] != "Pro" || snap.Resets["plan_percent_used"].Unix() != 1893456000) {
				t.Errorf("attributes = %v, resets = %v", snap.Attributes, snap.Resets)
			}
		})
	}
}

func TestAccounts(t *testing.T) {
	home := newHome(t)
	bin := filepath.Join(home, "bin")
	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", bin)
	if tools, accounts := Detect(); len(tools)+len(accounts) != 0 {
		t.Fatalf("detected %v %v on an empty machine", tools, accounts)
	}
	for _, name := range []string{"agy", "claude", "codex", "cursor"} {
		write(t, "", bin, name)
	}
	write(t, "{}", home, ".claude.json")
	write(t, "{not json", home, ".codex", "auth.json")
	write(t, "", home, ".codex-containers", "work", ".codex", "auth.json")
	write(t, "", home, ".codex-containers", "flat", "auth.json")
	write(t, "", home, ".agent-containers", "a", ".cursor", "cli-config.json")
	write(t, "", home, ".cursor-containers", "a", ".cursor", "cli-config.json")
	write(t, "", home, ".cursor-containers", "b", ".cursor", "cli-config.json")
	write(t, `{"token":{"access_token":"x"}}`, home, ".agy-containers", "ready", ".gemini", "antigravity-cli", "antigravity-oauth-token")
	write(t, "", home, ".agy-containers", "half", ".gemini", "oauth_creds.json")
	write(t, "", home, ".agy-containers", "new", "x")

	list := func(cfg config.Config) (out []string) {
		for _, a := range Accounts(cfg) {
			line := strings.Join([]string{a.ID, a.Box, strings.ReplaceAll(a.ConfigDir, home, "~"), strings.ReplaceAll(a.AuthFile, home, "~"), AccountStatus(a)}, " ")
			out = append(out, line)
		}
		return out
	}
	want := []string{
		"cursor-a a ~/.agent-containers/a/.cursor ~/.agent-containers/a/.config/cursor/auth.json Ready",
		"cursor-b b ~/.cursor-containers/b/.cursor ~/.cursor-containers/b/.config/cursor/auth.json Ready",
		"claude-code    Configured",
		"codex-flat flat ~/.codex-containers/flat ~/.codex-containers/flat/auth.json Ready",
		"codex-work work ~/.codex-containers/work/.codex ~/.codex-containers/work/.codex/auth.json Ready",
		"codex-cli  ~/.codex ~/.codex/auth.json Ready",
		"antigravity-half half ~/.agy-containers/half/.gemini/antigravity-cli  Authenticated",
		"antigravity-new new ~/.agy-containers/new/.gemini/antigravity-cli  Initialized",
		"antigravity-ready ready ~/.agy-containers/ready/.gemini/antigravity-cli  Ready",
	}
	if got := list(config.Config{AutoDetect: true}); !slices.Equal(got, want) {
		t.Errorf("accounts:\n%s", strings.Join(got, "\n"))
	}

	// Settings come first and win. What isn't found gets the default folder.
	write(t, `{"claudeAiOauth":{"accessToken":"x"}}`, home, ".claude", ".credentials.json")
	cfg := config.Config{
		Accounts: []core.AccountConfig{
			{ID: "cursor-b", Provider: "cursor", ProviderPaths: map[string]string{"config_dir": "/elsewhere/.cursor"}},
			{ID: "mine", Provider: "codex", Binary: "my-codex"},
		},
		AutoDetectedAccounts: []core.AccountConfig{{ID: "codex-work", Provider: "codex"}, {ID: "claude-code", Provider: "claude_code"}, {ID: "mine", Provider: "codex"}},
	}
	want = []string{
		"cursor-b b /elsewhere/.cursor  Ready",
		"mine  ~/.codex  Ready",
		"codex-work work ~/.codex-containers/work/.codex ~/.codex-containers/work/.codex/auth.json Ready",
		"claude-code   ~/.claude/.credentials.json Ready",
	}
	if got := list(cfg); !slices.Equal(got, want) {
		t.Errorf("accounts:\n%s", strings.Join(got, "\n"))
	}

	// The folders can be moved, and a tool without a box has a default account.
	t.Setenv("CURSOR_CONFIG_DIR", "/moved")
	for _, dir := range []string{".agent-containers", ".cursor-containers", ".agy-containers"} {
		_ = os.RemoveAll(filepath.Join(home, dir))
	}
	got := list(config.Config{AutoDetect: true})
	if got[0] != "cursor  /moved ~/.config/cursor/auth.json Ready" || got[len(got)-1] != "antigravity  ~/.gemini/antigravity-cli  Ready" {
		t.Errorf("accounts:\n%s", strings.Join(got, "\n"))
	}
	if p, ok := Get("codex"); !ok || p.Name != "Codex" {
		t.Errorf("Get(codex) = %+v", p)
	}
	if p, ok := Get("gone"); ok || p.Name != "gone" {
		t.Errorf("Get(gone) = %+v", p)
	}
}
