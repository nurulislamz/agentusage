package providers

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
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
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/testutil"
)

// TestMain makes a test without its own home fail instead of using the real sign-ins.
func TestMain(m *testing.M) {
	os.Setenv("HOME", "/nowhere")
	os.Exit(m.Run())
}

func handle(t *testing.T, h http.HandlerFunc) string {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

// answer replies with a JSON text, with status 400 if it is an error, or fails
// with a status code.
func answer(w http.ResponseWriter, reply any) {
	if status, ok := reply.(int); ok {
		http.Error(w, "SECRET", status)
		return
	}
	if strings.Contains(reply.(string), `"error"`) {
		w.WriteHeader(http.StatusBadRequest)
	}
	io.WriteString(w, cmp.Or(reply.(string), "{}"))
}

// check compares a reading with the expected status, percentages left (nil if
// it fails) and part of the message or error.
func check(t *testing.T, snap core.UsageSnapshot, err error, status core.Status, want map[string]float64, message string) {
	t.Helper()
	got := map[string]float64{}
	for key, m := range snap.Metrics {
		got[key] = m.Left()
	}
	if snap.Status != status || !maps.EqualFunc(got, want, func(a, b float64) bool { return a-b < 0.01 && b-a < 0.01 }) {
		t.Errorf("got %q (%s) %v\nwant %q %v", snap.Status, snap.Message, got, status, want)
	}
	if text := snap.Message + fmt.Sprint(err); (err != nil) != (want == nil) || !strings.Contains(text, message) || strings.Contains(snap.Message, "SECRET") {
		t.Errorf("message = %q, error = %v, want %q", snap.Message, err, message)
	}
}

// fakeAgy installs a script as agy and returns an account it can use.
func fakeAgy(t *testing.T, script string) core.AccountConfig {
	home := testutil.Home(t)
	testutil.Write(t, "#!/bin/sh\n"+script, home, "bin", "agy")
	return core.AccountConfig{ID: "a", Provider: "antigravity", ConfigDir: filepath.Join(home, ".gemini", "antigravity-cli")}
}

func TestAntigravityQuota(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	bucket := func(id string, left float64, reset time.Duration) string {
		return fmt.Sprintf(`{"id":%q,"remaining_fraction":%v,"reset_time":%q}`, id, left, now.Add(reset).Format(time.RFC3339))
	}
	report := func(buckets ...string) string {
		return `echo '{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"buckets":[` + strings.Join(buckets, ",") + `]}]}}}'`
	}
	for name, tc := range map[string]struct {
		script  string
		status  core.Status
		left    map[string]float64
		message string // of the snapshot or the error
	}{
		"the healthier pool decides": {
			report(bucket("gemini-5h", 0.5, time.Hour), bucket("gemini-weekly", 0.8, 50*time.Hour), bucket("3p-5h", 0, time.Hour), bucket("3p-weekly", 0.4, 50*time.Hour)),
			core.StatusOK, map[string]float64{"quota": 50, "quota_gemini_5h": 50, "quota_gemini_weekly": 80,
				"quota_3p_5h": 0, "quota_claude_5h": 0, "quota_3p_weekly": 40, "quota_claude_weekly": 40}, "",
		},
		"both pools nearly used up": {
			report(bucket("gemini-5h", 0.1, time.Hour), bucket("3p-5h", 0.05, time.Hour)),
			core.StatusNearLimit, map[string]float64{"quota": 10, "quota_gemini_5h": 10, "quota_3p_5h": 5, "quota_claude_5h": 5}, "",
		},
		"a used-up weekly limit disables the 5h one": {
			report(bucket("gemini-weekly", 0, 50*time.Hour), `{"id":"gemini-5h","remaining_fraction":1,"disabled":true}`),
			core.StatusLimited, map[string]float64{"quota": 0, "quota_gemini_weekly": 0, "quota_gemini_5h": 0}, "",
		},
		"weekly report alone is unused 5h": {
			report(bucket("gemini-weekly", 0.5, 50*time.Hour)),
			core.StatusOK, map[string]float64{"quota": 50, "quota_gemini_weekly": 50, "quota_gemini_5h": 100}, "",
		},
		"a passed reset": {
			report(bucket("gemini-5h", 0.1, -time.Minute)),
			core.StatusOK, map[string]float64{"quota": 100, "quota_gemini_5h": 100}, "",
		},
		"1970 is no reset": {
			report(`{"id":"gemini-5h","remaining_fraction":0.4,"reset_time":"1970-01-01T00:00:00Z"}`),
			core.StatusOK, map[string]float64{"quota": 40, "quota_gemini_5h": 40}, "",
		},
		"signed out":     {"echo 'Error: Please sign in to view account usage.' >&2; exit 1", core.StatusAuth, nil, "agentusage login a"},
		"too old":        {`echo 'Error: unexpected argument "usage".' >&2; exit 2`, "", nil, "1.5.22"},
		"another error":  {"printf '\nError: Verify your account: https://x.test/SECRET\n\nhttps://x.test/SECRET' >&2; exit 1", "", nil, "agy usage: Verify your account: (link)"},
		"a silent error": {"exit 1", "", nil, "exit status 1"},
		"no quotas":      {report(), "", nil, "no quotas"},
		"something else": {"echo hello", "", nil, "invalid character"},
	} {
		t.Run(name, func(t *testing.T) {
			acct := fakeAgy(t, tc.script)
			snap, err := fetchAntigravity(t.Context(), acct, core.UsageSnapshot{})
			check(t, snap, err, tc.status, tc.left, tc.message)
			if strings.Contains(fmt.Sprint(err), "SECRET") {
				t.Errorf("error = %v", err)
			}
		})
	}

	// agy runs in the account's own profile, one at a time.
	acct := fakeAgy(t, `[ "$*" = "usage --json" ] && [ -n "$AGY_CLI_FORCE_FILE_TOKEN_STORAGE" ] && [ "$BROWSER" = true ] || exit 1
/bin/mkdir "$HOME/running" || exit 1
/bin/sleep 0.05; /bin/rmdir "$HOME/running"
`+report(`{"id":"gemini-weekly","remaining_fraction":0.5}`))
	reset := time.Now().Add(48 * time.Hour)
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			snap, err := fetchAntigravity(context.Background(), acct, core.UsageSnapshot{Resets: map[string]time.Time{"quota_gemini_weekly": reset}})
			if err != nil || !snap.Resets["quota_gemini_weekly"].Equal(reset) {
				t.Errorf("resets = %v, error = %v", snap.Resets, err)
			}
		})
	}
	wg.Wait()

	testutil.Home(t)
	snap, err := fetchAntigravity(t.Context(), acct, core.UsageSnapshot{})
	check(t, snap, err, "", nil, "isn't installed")
	if antigravity.Timeout != time.Minute {
		t.Errorf("agy timeout = %s", antigravity.Timeout)
	}
}

// claudeAPI serves the usage and token endpoints. Each access token gets its
// reply, and the token endpoint answers with renewal.
func claudeAPI(t *testing.T, usage map[string]any, renewal any) (asked *[]string) {
	asked = &[]string{}
	testutil.Set(t, &claudeUsageURL, handle(t, func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		*asked = append(*asked, token)
		if r.Header.Get("anthropic-beta") == "" {
			t.Error("no anthropic-beta header")
		}
		answer(w, cmp.Or(usage[token], any(401)))
	}))
	testutil.Set(t, &claudeProfileURL, handle(t, func(w http.ResponseWriter, _ *http.Request) {
		answer(w, `{"organization":{"organization_type":"claude_max"}}`)
	}))
	testutil.Set(t, &claudeTokenURL, handle(t, func(w http.ResponseWriter, r *http.Request) {
		if r.UserAgent() != claudeUserAgent {
			t.Errorf("User-Agent = %q", r.UserAgent())
		}
		var fields map[string]string
		_ = json.NewDecoder(r.Body).Decode(&fields)
		*asked = append(*asked, fields["grant_type"]+" "+fields["refresh_token"]+fields["code"])
		if fields["grant_type"] == "authorization_code" && (fields["state"] == "" || fields["code_verifier"] == "") {
			t.Errorf("redeemed without state or verifier: %v", fields)
		}
		answer(w, renewal)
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
		"own sign-in revoked by code": {
			own: &config.OAuthToken{AccessToken: "own", RefreshToken: "r"},
			cli: inAnHour, renewal: `{"error":"invalid_grant"}`, message: signIn, asked: []string{"own", "refresh_token r"},
		},
		"own sign-in expired with no refresh": {
			own: &config.OAuthToken{AccessToken: "own", ExpiresAt: anHourAgo.Format(time.RFC3339)},
			cli: inAnHour, message: signIn,
		},
		"own sign-in can't be renewed right now": {
			own:     &config.OAuthToken{AccessToken: "own", RefreshToken: "r"},
			renewal: 503, message: "Claude Code CLI", asked: []string{"own", "refresh_token r"},
		},
		"the CLI's token":         {cli: inAnHour, usage: map[string]any{"cli": usage}, left: read, asked: []string{"cli"}},
		"the CLI's token expired": {cli: anHourAgo, message: signIn},
		"the CLI's token refused": {cli: inAnHour, message: signIn, asked: []string{"cli"}},
		"no sign-in at all":       {message: signIn},
		"rate limited":            {own: &config.OAuthToken{AccessToken: "own"}, cli: inAnHour, usage: map[string]any{"own": 429, "cli": usage}, message: "Claude Code CLI", asked: []string{"own"}},
	} {
		t.Run(name, func(t *testing.T) {
			home := testutil.Home(t)
			if tc.own != nil {
				if err := config.SaveOAuthToken(ClaudeSignIn, *tc.own); err != nil {
					t.Fatal(err)
				}
			}
			if !tc.cli.IsZero() {
				testutil.Write(t, fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"cli","expiresAt":%d}}`, tc.cli.UnixMilli()), home, ".claude", ".credentials.json")
			}
			asked := claudeAPI(t, tc.usage, tc.renewal)
			snap, err := fetchClaude(t.Context(), core.AccountConfig{Provider: "claude_code"}, core.UsageSnapshot{})
			check(t, snap, err, core.StatusOK, tc.left, tc.message)
			if tc.message != signIn && strings.Contains(snap.Message, signIn) {
				t.Errorf("message = %q", snap.Message)
			}
			if !slices.Equal(*asked, tc.asked) || tc.left != nil && snap.Attributes["plan_type"] != "max" {
				t.Errorf("asked %q, want %q; attributes = %v", *asked, tc.asked, snap.Attributes)
			}
			if limited := (*core.RateLimited)(nil); errors.As(err, &limited) != (name == "rate limited") {
				t.Errorf("error = %v", err)
			}
			if tc.left != nil && !snap.Resets["usage_five_hour"].Equal(inAnHour) {
				t.Errorf("resets = %v", snap.Resets)
			}
			if tc.renewal != nil && tc.left != nil {
				if creds, _ := config.LoadCredentials(); creds.OAuth[ClaudeSignIn].AccessToken != "renewed" || creds.OAuth[ClaudeSignIn].RefreshToken != "r" {
					t.Errorf("saved sign-in = %+v", creds.OAuth)
				}
			}
			if tc.own != nil && slices.Contains(*asked, "cli") {
				t.Errorf("CLI token used with own sign-in: asked %q", *asked)
			}
			if !tc.cli.IsZero() {
				got, _ := os.ReadFile(filepath.Join(home, ".claude", ".credentials.json"))
				if !strings.Contains(string(got), `"accessToken":"cli"`) {
					t.Errorf("CLI login changed: %s", got)
				}
			}
		})
	}

	// The plan is asked for once an hour, and may fail.
	testutil.Home(t)
	_ = config.SaveOAuthToken(ClaudeSignIn, config.OAuthToken{AccessToken: "own"})
	claudeAPI(t, map[string]any{"own": usage}, nil)
	testutil.Set(t, &claudeProfileURL, handle(t, func(w http.ResponseWriter, _ *http.Request) { answer(w, 500) }))
	for age, failed := range map[time.Duration]bool{time.Minute: false, 2 * time.Hour: true} {
		last := core.UsageSnapshot{Attributes: map[string]string{"plan_type": "pro", "plan_checked_at": now.Add(-age).Format(time.RFC3339)}}
		snap, err := fetchClaude(t.Context(), core.AccountConfig{}, last)
		if err != nil || snap.Attributes["plan_type"] != "pro" || (snap.Diagnostics["profile_error"] != "") != failed {
			t.Errorf("plan checked %s ago: %v, %+v", age, err, snap)
		}
	}
}

func TestClaudeLogin(t *testing.T) {
	testutil.Home(t)
	asked := claudeAPI(t, nil, `{"access_token":"new","refresh_token":"r","expires_in":3600}`)
	login := NewClaudeLogin()
	if u, err := url.Parse(login.URL); err != nil || u.Query().Get("state") != login.state || len(login.state) != 43 || u.Query().Get("code_challenge") == "" || u.Query().Get("scope") != claudeScope {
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

func TestClaudeRenewalSavesAfterCancel(t *testing.T) {
	testutil.Home(t)
	now := time.Now()
	if err := config.SaveOAuthToken(ClaudeSignIn, config.OAuthToken{
		AccessToken: "own", RefreshToken: "r", ExpiresAt: now.Add(time.Minute).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	testutil.Set(t, &claudeTokenURL, handle(t, func(w http.ResponseWriter, r *http.Request) {
		if r.UserAgent() != claudeUserAgent {
			t.Errorf("User-Agent = %q", r.UserAgent())
		}
		close(started)
		<-release
		answer(w, `{"access_token":"renewed","refresh_token":"r2","expires_in":3600}`)
	}))
	testutil.Set(t, &claudeUsageURL, handle(t, func(w http.ResponseWriter, _ *http.Request) {
		answer(w, `{"five_hour":{"utilization":0}}`)
	}))
	testutil.Set(t, &claudeProfileURL, handle(t, func(w http.ResponseWriter, _ *http.Request) {
		answer(w, `{"organization":{"organization_type":"claude_max"}}`)
	}))
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-started
		cancel()
		close(release)
	}()
	_, err := fetchClaude(ctx, core.AccountConfig{Provider: "claude_code"}, core.UsageSnapshot{})
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v", err)
	}
	creds, _ := config.LoadCredentials()
	if creds.OAuth[ClaudeSignIn].AccessToken != "renewed" || creds.OAuth[ClaudeSignIn].RefreshToken != "r2" {
		t.Errorf("saved sign-in = %+v", creds.OAuth[ClaudeSignIn])
	}
}

func TestClaudeRetryAfter(t *testing.T) {
	testutil.Home(t)
	if err := config.SaveOAuthToken(ClaudeSignIn, config.OAuthToken{AccessToken: "own"}); err != nil {
		t.Fatal(err)
	}
	testutil.Set(t, &claudeUsageURL, handle(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "90")
		http.Error(w, "slow", http.StatusTooManyRequests)
	}))
	_, err := fetchClaude(t.Context(), core.AccountConfig{Provider: "claude_code"}, core.UsageSnapshot{})
	limited := (*core.RateLimited)(nil)
	if !errors.As(err, &limited) || limited.Wait != 90*time.Second {
		t.Errorf("error = %v", err)
	}
}

func TestCodexUsage(t *testing.T) {
	const window = `{"used_percent":%v,"limit_window_seconds":%d,"reset_at":1893456000}`
	limits := func(primary, secondary any) string {
		return fmt.Sprintf(`{"plan_type":"team","rate_limit":{"primary_window":`+window+`,"secondary_window":`+window+`}}`, primary, 18000, secondary, 604800)
	}
	const signIn = "agentusage login codex-work"
	signedIn := `{"account_id":"acct","tokens":{"access_token":"token"}}`
	for name, tc := range map[string]struct {
		auth string
		live any

		status  core.Status
		left    map[string]float64
		message string
	}{
		"live":           {signedIn, limits(3, 33), core.StatusOK, map[string]float64{"rate_limit_primary": 97, "rate_limit_secondary": 67}, ""},
		"near the limit": {signedIn, limits(3, 92), core.StatusNearLimit, map[string]float64{"rate_limit_primary": 97, "rate_limit_secondary": 8}, ""},
		"at the limit":   {signedIn, limits(100, 5), core.StatusLimited, map[string]float64{"rate_limit_primary": 0, "rate_limit_secondary": 95}, ""},
		"other limits": {signedIn, `{"plan_type":"team","rate_limit_status":{"code_review_rate_limit":{"primary":{"remaining_percent":40}},"additional_rate_limits":[
				{"limit_name":"Codex-Other","rate_limit":{"primary_window":{"used_percent":55}}},{"metered_feature":"codex","rate_limit":{"primary_window":{"used_percent":9}}}]}}`,
			core.StatusOK, map[string]float64{"rate_limit_code_review_primary": 40, "rate_limit_codex_other_primary": 45}, ""},
		"credits": {signedIn, `{"plan_type":"team","spend_control":{"individual_limit":{"limit":"200","used":"50","reset_at":1893456000}}}`,
			core.StatusOK, map[string]float64{"codex_credit_limit": 150, "codex_credit_percent_used": 75}, ""},
		"no limits":  {signedIn, `{"plan_type":"team"}`, core.StatusOK, map[string]float64{}, ""},
		"rejected":   {signedIn, 401, core.StatusAuth, nil, signIn},
		"forbidden":  {signedIn, 403, core.StatusAuth, nil, signIn},
		"outage":     {signedIn, 500, "", nil, ""},
		"signed out": {"", nil, core.StatusAuth, nil, signIn},
	} {
		t.Run(name, func(t *testing.T) {
			testutil.Home(t)
			dir := t.TempDir()
			if tc.auth != "" {
				testutil.Write(t, tc.auth, dir, "auth.json")
			}
			api := handle(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/backend-api/wham/usage" || r.Header.Get("Authorization") != "Bearer token" || r.Header.Get("ChatGPT-Account-Id") != "acct" || r.UserAgent() != "codex-cli" {
					t.Errorf("%s %v", r.URL.Path, r.Header)
				}
				answer(w, tc.live)
			})
			testutil.Write(t, "# comment\nchatgpt_base_url = \""+api+"/backend-api/\" # x\n", dir, "config.toml")
			snap, err := fetchCodex(t.Context(), core.AccountConfig{ID: "codex-work", Provider: "codex", ConfigDir: dir}, core.UsageSnapshot{})
			check(t, snap, err, tc.status, tc.left, tc.message)
			if err == nil && snap.Attributes["plan_type"] != "team" {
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
	for name, tc := range map[string]struct {
		auth         string
		period, plan any

		status  core.Status
		left    map[string]float64
		message string
	}{
		"usage": {"token", `{"billingCycleEnd":"1893456000000","planUsage":{"totalPercentUsed":10,"autoPercentUsed":0,"apiPercentUsed":25.5}}`, `{"planInfo":{"planName":"Pro"}}`,
			core.StatusOK, map[string]float64{"plan_percent_used": 90, "plan_auto_percent_used": 100, "plan_api_percent_used": 74.5}, ""},
		"older answer": {"token", `{"planPercentUsed":10,"planAutoPercentUsed":0}`, `{"planName":"Pro","billingCycleEnd":1893456000}`,
			core.StatusOK, map[string]float64{"plan_percent_used": 90}, ""},
		"used up": {"token", `{"billingCycleEnd":"2030-01-01T00:00:00Z","planUsage":{"totalPercentUsed":50,"apiPercentUsed":100}}`, `{"planName":"Pro"}`,
			core.StatusLimited, map[string]float64{"plan_percent_used": 50, "plan_api_percent_used": 0}, "Monthly usage"},
		"included usage used up": {"token", `{"planUsage":{"totalPercentUsed":100,"autoPercentUsed":20}}`, `{"planName":"Pro","billingCycleEnd":1893456000}`,
			core.StatusOK, map[string]float64{"plan_percent_used": 0, "plan_auto_percent_used": 80}, ""},
		"session expired": {"token", 401, 401, core.StatusAuth, nil, "Re-Auth"},
		"outage":          {"token", 500, 500, "", nil, ""},
		"signed out":      {"", nil, nil, core.StatusAuth, nil, "Re-Auth"},
	} {
		t.Run(name, func(t *testing.T) {
			testutil.Home(t)
			box := t.TempDir()
			testutil.Write(t, `{"accessToken":"`+tc.auth+`"}`, box, ".config", "cursor", "auth.json")
			api := handle(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer token" || r.Header.Get("Connect-Protocol-Version") != "1" {
					t.Errorf("%s %v", r.Method, r.Header)
				}
				answer(w, map[string]any{"GetCurrentPeriodUsage": tc.period, "GetPlanInfo": tc.plan}[filepath.Base(r.URL.Path)])
			})
			snap, err := fetchCursor(t.Context(), core.AccountConfig{ConfigDir: filepath.Join(box, ".cursor"), BaseURL: api}, core.UsageSnapshot{})
			check(t, snap, err, tc.status, tc.left, tc.message)
			if tc.left != nil && (snap.Attributes["plan_tier"] != "Pro" || snap.Resets["plan_percent_used"].Unix() != 1893456000) {
				t.Errorf("attributes = %v, resets = %v", snap.Attributes, snap.Resets)
			}
		})
	}
}

func TestAccounts(t *testing.T) {
	home := testutil.Home(t)
	if tools, accounts := Detect(); len(tools)+len(accounts) != 0 {
		t.Fatalf("detected %v %v on an empty machine", tools, accounts)
	}
	for _, name := range []string{"agy", "claude", "codex", "cursor"} {
		testutil.Write(t, "", home, "bin", name)
	}
	testutil.Write(t, "{}", home, ".claude.json")
	testutil.Write(t, "{not json", home, ".codex", "auth.json")
	testutil.Write(t, "", home, ".codex-containers", "work", ".codex", "auth.json")
	testutil.Write(t, "", home, ".codex-containers", "flat", "auth.json")
	testutil.Write(t, "", home, ".agent-containers", "a", ".cursor", "cli-config.json")
	testutil.Write(t, "", home, ".cursor-containers", "a", ".cursor", "cli-config.json")
	testutil.Write(t, "", home, ".cursor-containers", "b", ".cursor", "cli-config.json")
	testutil.Write(t, `{"token":{"access_token":"x"}}`, home, ".agy-containers", "ready", ".gemini", "antigravity-cli", "antigravity-oauth-token")
	testutil.Write(t, "", home, ".agy-containers", "half", ".gemini", "oauth_creds.json")
	testutil.Write(t, "", home, ".agy-containers", "new", "x")

	check := func(cfg config.Config, want ...string) {
		t.Helper()
		var out []string
		for _, a := range Accounts(cfg) {
			out = append(out, strings.ReplaceAll(strings.Join([]string{a.ID, a.Box, a.ConfigDir, a.AuthFile, AccountStatus(a)}, " "), home, "~"))
		}
		if !slices.Equal(out, want) {
			t.Errorf("accounts:\n%s", strings.Join(out, "\n"))
		}
	}
	check(config.Config{AutoDetect: true},
		"cursor-a a ~/.agent-containers/a/.cursor ~/.agent-containers/a/.config/cursor/auth.json Ready",
		"cursor-b b ~/.cursor-containers/b/.cursor ~/.cursor-containers/b/.config/cursor/auth.json Ready",
		"claude-code    Configured",
		"codex-flat flat ~/.codex-containers/flat ~/.codex-containers/flat/auth.json Ready",
		"codex-work work ~/.codex-containers/work/.codex ~/.codex-containers/work/.codex/auth.json Ready",
		"codex-cli  ~/.codex ~/.codex/auth.json Ready",
		"antigravity-half half ~/.agy-containers/half/.gemini/antigravity-cli  Authenticated",
		"antigravity-new new ~/.agy-containers/new/.gemini/antigravity-cli  Initialized",
		"antigravity-ready ready ~/.agy-containers/ready/.gemini/antigravity-cli  Ready",
	)

	// Settings come first and win. What isn't found gets the default folder.
	testutil.Write(t, `{"claudeAiOauth":{"accessToken":"x"}}`, home, ".claude", ".credentials.json")
	check(config.Config{
		Accounts: []core.AccountConfig{
			{ID: "cursor-b", Provider: "cursor", ProviderPaths: map[string]string{"config_dir": "/elsewhere/.cursor"}},
			{ID: "mine", Provider: "codex", Binary: "my-codex"},
		},
		AutoDetectedAccounts: []core.AccountConfig{{ID: "codex-work", Provider: "codex"}, {ID: "claude-code", Provider: "claude_code"}, {ID: "mine", Provider: "codex"}},
	},
		"cursor-b b /elsewhere/.cursor  Ready",
		"mine  ~/.codex  Ready",
		"codex-work work ~/.codex-containers/work/.codex ~/.codex-containers/work/.codex/auth.json Ready",
		"claude-code   ~/.claude/.credentials.json Ready",
	)

	// The folders can be moved, and a tool without a box has a default account.
	t.Setenv("CURSOR_CONFIG_DIR", "/moved")
	for _, dir := range []string{".agent-containers", ".cursor-containers", ".agy-containers"} {
		_ = os.RemoveAll(filepath.Join(home, dir))
	}
	check(config.Config{AutoDetect: true},
		"cursor  /moved ~/.config/cursor/auth.json Ready",
		"claude-code   ~/.claude/.credentials.json Ready",
		"codex-flat flat ~/.codex-containers/flat ~/.codex-containers/flat/auth.json Ready",
		"codex-work work ~/.codex-containers/work/.codex ~/.codex-containers/work/.codex/auth.json Ready",
		"codex-cli  ~/.codex ~/.codex/auth.json Ready",
		"antigravity  ~/.gemini/antigravity-cli  Ready",
	)
	for id, name := range map[string]string{"codex": "Codex", "gone": "gone"} {
		if p, ok := Get(id); ok != (id == "codex") || p.Name != name {
			t.Errorf("Get(%s) = %+v, %v", id, p, ok)
		}
	}
}
