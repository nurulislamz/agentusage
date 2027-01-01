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
)

// TestMain keeps the tests away from the real sign-ins and CLIs.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "agentusage-test-")
	if err != nil {
		panic(err)
	}
	for _, key := range []string{"CODEX_CONFIG_DIR", "CURSOR_CONFIG_DIR", "ANTIGRAVITY_CONFIG_DIR"} {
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

// fakeAgy installs a script as agy and returns an account it can use.
func fakeAgy(t *testing.T, script string) core.AccountConfig {
	bin, home := t.TempDir(), t.TempDir()
	write(t, "#!/bin/sh\n"+script, bin, "agy")
	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", bin)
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
			check(t, snap, tc.status, tc.left)
			if text := snap.Message + fmt.Sprint(err); (err != nil) != (tc.left == nil) || !strings.Contains(text, tc.message) || strings.Contains(text, "SECRET") {
				t.Errorf("message = %q, error = %v", snap.Message, err)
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

	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", "")
	if _, err := fetchAntigravity(t.Context(), acct, core.UsageSnapshot{}); err == nil || !strings.Contains(err.Error(), "isn't installed") {
		t.Errorf("without agy: %v", err)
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
	set(t, &claudeProfileURL, handle(t, func(w http.ResponseWriter, _ *http.Request) {
		answer(w, `{"organization":{"organization_type":"claude_max"}}`)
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
		"the CLI's token":         {cli: inAnHour, usage: map[string]any{"cli": usage}, left: read, asked: []string{"cli"}},
		"the CLI's token expired": {cli: anHourAgo, message: signIn},
		"the CLI's token refused": {cli: inAnHour, message: signIn, asked: []string{"cli"}},
		"no sign-in at all":       {message: signIn},
		"rate limited":            {own: &config.OAuthToken{AccessToken: "own"}, cli: inAnHour, usage: map[string]any{"own": 429, "cli": usage}, message: "Claude Code CLI", asked: []string{"own"}},
	} {
		t.Run(name, func(t *testing.T) {
			home := newHome(t)
			if tc.own != nil {
				if err := config.SaveOAuthToken(ClaudeSignIn, *tc.own); err != nil {
					t.Fatal(err)
				}
			}
			if !tc.cli.IsZero() {
				write(t, fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"cli","expiresAt":%d}}`, tc.cli.UnixMilli()), home, ".claude", ".credentials.json")
			}
			asked := claudeAPI(t, tc.usage, func() any { return tc.renewal })
			snap, err := fetchClaude(t.Context(), core.AccountConfig{Provider: "claude_code"}, core.UsageSnapshot{})
			check(t, snap, core.StatusOK, tc.left)
			if (err == nil) != (tc.left != nil) {
				t.Errorf("error = %v", err)
			}
			if !strings.Contains(snap.Message, tc.message) || tc.message != signIn && strings.Contains(snap.Message, signIn) {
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
		})
	}

	// The plan is asked for once an hour, and may fail.
	newHome(t)
	_ = config.SaveOAuthToken(ClaudeSignIn, config.OAuthToken{AccessToken: "own"})
	claudeAPI(t, map[string]any{"own": usage}, nil)
	set(t, &claudeProfileURL, handle(t, func(w http.ResponseWriter, _ *http.Request) { answer(w, 500) }))
	for age, failed := range map[time.Duration]bool{time.Minute: false, 2 * time.Hour: true} {
		last := core.UsageSnapshot{Attributes: map[string]string{"plan_type": "pro", "plan_checked_at": now.Add(-age).Format(time.RFC3339)}}
		snap, err := fetchClaude(t.Context(), core.AccountConfig{}, last)
		if err != nil || snap.Attributes["plan_type"] != "pro" || (snap.Diagnostics["profile_error"] != "") != failed {
			t.Errorf("plan checked %s ago: %v, %+v", age, err, snap)
		}
	}
}

func TestClaudeLogin(t *testing.T) {
	newHome(t)
	asked := claudeAPI(t, nil, func() any { return `{"access_token":"new","refresh_token":"r","expires_in":3600}` })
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

func TestCodexUsage(t *testing.T) {
	const window = `{"used_percent":%v,"limit_window_seconds":%d,"reset_at":1893456000}`
	limits := func(primary, secondary any) string {
		return fmt.Sprintf(`{"plan_type":"team","rate_limit":{"primary_window":`+window+`,"secondary_window":`+window+`}}`, primary, 18000, secondary, 604800)
	}
	signedIn := `{"account_id":"acct","tokens":{"access_token":"token"}}`
	for name, tc := range map[string]struct {
		auth string
		live any

		status core.Status
		left   map[string]float64
	}{
		"live":           {signedIn, limits(3, 33), core.StatusOK, map[string]float64{"rate_limit_primary": 97, "rate_limit_secondary": 67}},
		"near the limit": {signedIn, limits(3, 92), core.StatusNearLimit, map[string]float64{"rate_limit_primary": 97, "rate_limit_secondary": 8}},
		"at the limit":   {signedIn, limits(100, 5), core.StatusLimited, map[string]float64{"rate_limit_primary": 0, "rate_limit_secondary": 95}},
		"other limits": {signedIn, `{"plan_type":"team","rate_limit_status":{"code_review_rate_limit":{"primary":{"remaining_percent":40}},"additional_rate_limits":[
				{"limit_name":"Codex-Other","rate_limit":{"primary_window":{"used_percent":55}}},{"metered_feature":"codex","rate_limit":{"primary_window":{"used_percent":9}}}]}}`,
			core.StatusOK, map[string]float64{"rate_limit_code_review_primary": 40, "rate_limit_codex_other_primary": 45}},
		"credits": {signedIn, `{"plan_type":"team","spend_control":{"individual_limit":{"limit":"200","used":"50","reset_at":1893456000}}}`,
			core.StatusOK, map[string]float64{"codex_credit_limit": 150, "codex_credit_percent_used": 75}},
		"no limits":  {signedIn, `{"plan_type":"team"}`, core.StatusOK, nil},
		"rejected":   {signedIn, 401, core.StatusAuth, nil},
		"forbidden":  {signedIn, 403, core.StatusAuth, nil},
		"outage":     {signedIn, 500, "", nil},
		"signed out": {"", nil, core.StatusAuth, nil},
	} {
		t.Run(name, func(t *testing.T) {
			newHome(t)
			dir := t.TempDir()
			if tc.auth != "" {
				write(t, tc.auth, dir, "auth.json")
			}
			api := handle(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/backend-api/wham/usage" || r.Header.Get("Authorization") != "Bearer token" || r.Header.Get("ChatGPT-Account-Id") != "acct" || r.UserAgent() != "codex-cli" {
					t.Errorf("%s %v", r.URL.Path, r.Header)
				}
				answer(w, tc.live)
			})
			write(t, "# comment\nchatgpt_base_url = \""+api+"/backend-api/\" # x\n", dir, "config.toml")
			snap, err := fetchCodex(t.Context(), core.AccountConfig{ID: "codex-work", Provider: "codex", ConfigDir: dir}, core.UsageSnapshot{})
			check(t, snap, tc.status, tc.left)
			if (err != nil) != (tc.status == core.StatusAuth || tc.status == "") || tc.status == core.StatusAuth && !strings.Contains(snap.Message, "agentusage login codex-work") {
				t.Errorf("message = %q, error = %v", snap.Message, err)
			}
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
			newHome(t)
			box := t.TempDir()
			write(t, `{"accessToken":"`+tc.auth+`"}`, box, ".config", "cursor", "auth.json")
			api := handle(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer token" || r.Header.Get("Connect-Protocol-Version") != "1" {
					t.Errorf("%s %v", r.Method, r.Header)
				}
				answer(w, map[string]any{"GetCurrentPeriodUsage": tc.period, "GetPlanInfo": tc.plan}[filepath.Base(r.URL.Path)])
			})
			snap, err := fetchCursor(t.Context(), core.AccountConfig{ConfigDir: filepath.Join(box, ".cursor"), BaseURL: api}, core.UsageSnapshot{})
			check(t, snap, tc.status, tc.left)
			if (err != nil) != (tc.left == nil) || !strings.Contains(snap.Message, tc.message) {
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
