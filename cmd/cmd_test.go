package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

// This binary is also agentusage itself, for tests that need it to run.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && (os.Args[1] == "serve" || os.Args[1] == "daemon") {
		if NewRootCommand().Execute() != nil {
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

// newHome makes an empty home folder, where only scripts are found as tools.
func newHome(t *testing.T, scripts map[string]string) string {
	t.Helper()
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	for name, value := range map[string]string{
		"HOME": home, "XDG_STATE_HOME": home + "/state", "PATH": bin + ":/usr/bin:/bin", "AGENTUSAGE_DETECT_BIN_DIRS": bin,
		"CODEX_CONFIG_DIR": "", "CURSOR_CONFIG_DIR": "", "ANTIGRAVITY_CONFIG_DIR": "", "AGENTUSAGE_SERVE_TOKEN": "", "AGENTUSAGE_SERVE_BASE_PATH": "",
	} {
		t.Setenv(name, value)
	}
	for name, script := range scripts {
		write(t, filepath.Join(bin, name), "#!/bin/sh\n"+script+"\n")
	}
	return home
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
}

func run(args ...string) (string, error) {
	var out bytes.Buffer
	root := NewRootCommand()
	root.SetOut(&out)
	root.SetErr(io.Discard)
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), err
}

// want runs a command that works, and looks for texts in its output.
func want(t *testing.T, args string, texts ...string) string {
	t.Helper()
	out, err := run(strings.Fields(args)...)
	if err != nil {
		t.Fatalf("%s: %v", args, err)
	}
	for _, text := range texts {
		if !strings.Contains(out, text) {
			t.Errorf("%s: no %q in\n%s", args, text, out)
		}
	}
	return out
}

func wantError(t *testing.T, args, text string) {
	t.Helper()
	if _, err := run(strings.Fields(args)...); err == nil || !strings.Contains(err.Error(), text) {
		t.Errorf("%s: error %v, want %q", args, err, text)
	}
}

func TestCommands(t *testing.T) {
	newHome(t, nil)
	help := want(t, "--help", "Everyday Commands:", "Advanced Service Administration:")
	var names []string
	for _, m := range regexp.MustCompile(`(?m)^  (\w+)  +[A-Z]`).FindAllStringSubmatch(help, -1) {
		names = append(names, m[1])
	}
	if got := strings.Join(names, " "); got != "doctor get list login logout serve daemon help" {
		t.Errorf("commands: %s", got)
	}
	want(t, "--version", "agentusage version dev")
	want(t, "daemon --help", "install", "uninstall", "status", "run ", "--interval", "--snapshots-path", "--verbose")
	wantError(t, "nonsense", "unknown command")
	wantError(t, "get", "accepts 1 arg")
	wantError(t, "login nope", "unknown account")
	wantError(t, "logout", "accepts 1 arg")
	wantError(t, "serve --detach --stop", "none of the others can be")

	write(t, config.Path(), "{")
	wantError(t, "", config.Path())
	want(t, "list -q")
	want(t, "doctor", "[FAIL] Config: "+config.Path())
}

func TestList(t *testing.T) {
	home := newHome(t, map[string]string{"claude": "", "codex": ""})
	write(t, home+"/.claude/.credentials.json", `{"claudeAiOauth":{"accessToken":"x"}}`)
	write(t, home+"/.codex-containers/work/.codex/auth.json", "{}")
	write(t, home+"/.agent-containers/work/.cursor/x", "")
	write(t, config.Path(), `{"accounts":[{"id":"extra","provider":"codex","auth":"oauth"}]}`)
	var items []listItem
	if err := json.Unmarshal([]byte(want(t, "list")), &items); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(items, []listItem{
		{ID: "claude-code", Provider: "claude_code", Auth: "local", Status: "Ready", Source: "file:" + home + "/.claude/.credentials.json"},
		{ID: "codex-work", Provider: "codex", Auth: "local", Status: "Ready", BoxName: "work"},
		{ID: "extra", Provider: "codex", Auth: "oauth", Status: "Configured"},
		{ID: "cursor-work", Provider: "cursor", Auth: "local", Status: "Ready", BoxName: "work"},
	}) {
		t.Errorf("accounts: %+v", items)
	}
	if got := want(t, "ls -q"); got != "claude-code\ncodex-work\nextra\ncursor-work\n" {
		t.Errorf("IDs: %q", got)
	}
	if want(t, "list --format JSON") != want(t, "list --json -q") || want(t, "list --format ids") != want(t, "list -q") {
		t.Error("the flags for a format don't match the format")
	}
	want(t, "list --format table", "ID           PROVIDER     AUTH   STATUS\n", "\nextra        codex        oauth  Configured\n")
	wantError(t, "list --format xml", `unknown format "xml"`)

	newHome(t, nil)
	if got := want(t, "list --json"); got != "[]\n" {
		t.Errorf("without accounts: %q", got)
	}
}

func TestFindAccount(t *testing.T) {
	var accounts []core.AccountConfig
	for _, id := range []string{"claude-code", "cursor-shared", "cursor-Physics", "codex-cli", "codex-solo", "antigravity", "antigravity-shared", "antigravity-chaos"} {
		provider, _, _ := strings.Cut(id, "-")
		accounts = append(accounts, core.AccountConfig{ID: id, Provider: provider})
	}
	for name, want := range map[string]string{
		"claude-code": "claude-code", " Codex-CLI ": "codex-cli", "antigravity": "antigravity",
		"agy-chaos": "antigravity-chaos", "AGY-Chaos": "antigravity-chaos", "agy/chaos": "antigravity-chaos", "chaos": "antigravity-chaos",
		"shared": "antigravity-shared", "cursor/shared": "cursor-shared", "cursor:physics": "cursor-Physics", "physics": "cursor-Physics", "solo": "codex-solo",
		"cla": "claude-code", "cursor-p": "cursor-Physics", "antigravity-c": "antigravity-chaos",
		"cursor": "", "co": "", "nothing": "", "": "", " ": "",
	} {
		if got, ok := findAccount(accounts, name); got.ID != want || ok != (want != "") {
			t.Errorf("%q finds %q, want %q", name, got.ID, want)
		}
	}
	if _, ok := findAccount(accounts[:1], ""); ok {
		t.Error("no name finds the only account")
	}
}

func TestGetPicksAWindow(t *testing.T) {
	soon, later := time.Now().Add(2*time.Hour+30*time.Second), time.Now().Add(80*time.Hour)
	antigravity := core.NewUsageSnapshot("antigravity", "a")
	antigravity.SetQuota("quota_gemini_5h", "5h", 70, soon)
	antigravity.SetQuota("quota_3p_5h", "5h", 40, time.Time{})
	antigravity.SetQuota("quota_gemini_weekly", "7d", 20, later)
	antigravity.SetQuota("quota", "quota", 40, soon)
	cursor := core.NewUsageSnapshot("cursor", "c")
	cursor.SetQuota("plan_percent_used", "monthly", 83, later)
	cursor.SetQuota("plan_api_percent_used", "monthly", 2, later)
	codex := core.NewUsageSnapshot("codex", "x")
	codex.SetQuota("rate_limit_primary", "5h", 50, soon)
	codex.SetQuota("rate_limit_other", "5h", 50, later)
	codex.Metrics["credits"] = core.Metric{Limit: 10, Used: 9, Unit: "credits", Window: "monthly"}
	for _, tc := range []struct {
		snap         core.UsageSnapshot
		window       string
		shown, pools string
		left         float64 // -1 for no reading
		resets       string
	}{
		{antigravity, "", "5h", "3p_5h gemini_5h", 40, ""},
		{antigravity, " 5H ", "5h", "3p_5h gemini_5h", 40, ""},
		{antigravity, "session", "session", "3p_5h gemini_5h", 40, ""},
		{antigravity, "weekly", "weekly", "gemini_weekly", 20, "3d 7h"},
		{antigravity, "gemini", "gemini", "gemini_5h gemini_weekly", 20, "3d 7h"},
		{antigravity, "all", "all", "3p_5h gemini_5h gemini_weekly quota", 20, "3d 7h"},
		{antigravity, "monthly", "quota", "", 40, "2h 0m"},
		{cursor, "all", "all", "plan_api_percent_used plan_percent_used", 83, "3d 7h"},
		{cursor, "5h", "5h", "", -1, ""},
		{codex, "all", "all", "credits rate_limit_other rate_limit_primary", 50, "3d 7h"},
		{codex, "monthly", "monthly", "credits", 1, ""},
	} {
		res := newGetResult(tc.snap, tc.window)
		var pools []string
		for name := range res.Pools {
			pools = append(pools, name)
		}
		slices.Sort(pools)
		left, resets := -1.0, ""
		if res.reading != nil {
			left, resets = res.Remaining, res.ResetsIn
		}
		if res.Window != tc.shown || strings.Join(pools, " ") != tc.pools || left != tc.left || resets != tc.resets {
			t.Errorf("%s %q: %s, pools %v, %v left, resets in %q; want %+v", tc.snap.ProviderID, tc.window, res.Window, pools, left, resets, tc)
		}
	}
}

func TestGet(t *testing.T) {
	home := newHome(t, nil)
	var mu sync.Mutex
	polls := map[string]int{}
	slow := make(chan struct{})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		polls[r.Header.Get("Authorization")]++
		mu.Unlock()
		if r.Header.Get("Authorization") == "Bearer slow" {
			<-slow
		}
		fmt.Fprint(w, `{"planUsage":{"totalPercentUsed":37.6}}`)
	}))
	defer api.Close()
	defer close(slow)
	cfg := config.DefaultConfig()
	cfg.AutoDetect = false
	for _, id := range []string{"one", "other", "slow"} {
		dir := filepath.Join(home, id)
		write(t, dir+"/auth.json", `{"accessToken":"`+id+`"}`)
		cfg.Accounts = append(cfg.Accounts, core.AccountConfig{ID: "cursor-" + id, Provider: "cursor", BaseURL: api.URL, ProviderPaths: map[string]string{"config_dir": dir, "auth_file": dir + "/auth.json"}})
	}
	cfg.Accounts = append(cfg.Accounts, core.AccountConfig{ID: "old", Provider: "gone"})
	data, _ := json.Marshal(cfg)
	write(t, config.Path(), string(data))

	if got := want(t, "get one -w all"); got != `{
  "id": "cursor-one",
  "provider": "cursor",
  "status": "OK",
  "window": "all",
  "limit": 100,
  "used": 37.6,
  "remaining": 62.4,
  "unit": "%",
  "pools": {
    "plan_percent_used": {
      "limit": 100,
      "used": 37.6,
      "remaining": 62.4,
      "unit": "%",
      "window": "monthly"
    }
  }
}
` {
		t.Errorf("get: %s", got)
	}
	if got := want(t, "get cursor/one -w monthly --plain"); got != "62%\n" {
		t.Errorf("--plain: %q", got)
	}
	mu.Lock()
	if polls["Bearer one"] != 4 || polls["Bearer other"] != 0 { // each reads two things
		t.Errorf("polls: %v", polls)
	}
	mu.Unlock()
	want(t, "get one --window monthly --format table", "Account ID:  cursor-one\n", "Remaining:   62.4%\nUsed:        37.6%\n", "\nPools:\n  plan_percent_used:  62.4% remaining  (resets in unknown)\n")
	if got := want(t, "get one -p"); got != "unknown\n" {
		t.Errorf("without a 5h quota: %q", got)
	}
	if got := want(t, "get old --format PLAIN"); got != "unsupported provider gone\n" {
		t.Errorf("of an unknown provider: %q", got)
	}
	if got := want(t, "get old"); strings.Contains(got, "remaining") || strings.Contains(got, "pools") {
		t.Errorf("made up a reading: %s", got)
	}
	wantError(t, "get slow --timeout 50ms", "fetch usage for cursor-slow (cursor): context deadline exceeded")
	wantError(t, "get nobody", `unknown account or box "nobody"`)
	wantError(t, "get one --format yaml", `unknown format "yaml"`)
}

func TestDoctor(t *testing.T) {
	home := newHome(t, map[string]string{"codex": ""})
	t.Setenv("COLORTERM", "")
	t.Setenv("TERM", "dumb")
	want(t, "doctor", "[ OK ] System: linux/", "(dev (unknown) built unknown)", "[ OK ] Binary: ", "[WARN] Terminal: standard ANSI", "[INFO] Config: "+config.Path(), "[INFO] Credentials: ",
		"[INFO] Daemon Service: not installed", "[INFO] Daemon Runtime: not running", "[INFO] Snapshots File: ", "[ OK ] Detected Tools (1): Codex", "[WARN] Active Accounts: no", "Result: Healthy with 2 warning(s) (3 passed).")

	t.Setenv("TERM", "xterm-256color")
	write(t, home+"/.codex/auth.json", "{}")
	write(t, config.Path(), `{"theme":"Nord","accounts":[{"id":"a","provider":"codex"}]}`)
	write(t, config.CredentialsPath(), `{"oauth":{"x":{}}}`)
	write(t, config.SnapshotsPath(), "nonsense")
	write(t, unitPath(), "")
	want(t, "doctor", "[INFO] Terminal: 256-color mode", "(1 configured accounts, theme: Nord, 0.1 KB)", "(1 OAuth tokens, 0.0 KB)", "has mode 0755 (recommended: 0600)",
		"[ OK ] Daemon Service: installed", "[WARN] Daemon Runtime: service installed but not running", "[FAIL] Snapshots File: ", "[ OK ] Active Accounts (1 across 1 providers): codex", "Result: Issues detected (1 failed, 2 warning(s), ")

	want(t, "doctor --detect", "Tools detected:\n  Codex  "+home+"/bin/codex\n", "  codex     codex-cli  local  "+home+"/.codex/auth.json\n", "No accounts found for:\n  - antigravity\n  - claude_code\n  - cursor\n")
	want(t, "doctor --detect --all", "All registered providers:\n", "  - codex\n")
}

func TestDashboardURL(t *testing.T) {
	for addr, want := range map[string]string{
		"127.0.0.1:8080": "http://127.0.0.1:8080/x/", "0.0.0.0:80": "http://127.0.0.1:80/x/", "[::]:80": "http://127.0.0.1:80/x/", ":80": "http://127.0.0.1:80/x/",
		"[::1]:80": "http://[::1]:80/x/", "10.0.0.5:80": "http://10.0.0.5:80/x/",
	} {
		if got := dashboardURL(addr, "/x"); got != want {
			t.Errorf("%s: %s, want %s", addr, got, want)
		}
	}
}

func TestServeInTheBackground(t *testing.T) {
	newHome(t, nil)
	t.Setenv("AGENTUSAGE_SERVE_BASE_PATH", "/usage")
	args := os.Args
	defer func() { os.Args = args }()
	command := func(text string) string {
		os.Args = append([]string{args[0]}, strings.Fields(text)...)
		return text
	}
	want(t, "serve --stop", "is not running")
	wantError(t, command("serve --detach --listen :0"), "refusing to listen")
	wantError(t, command("serve --detach --source nowhere"), "unsupported source")

	out := want(t, command("serve --demo --detach --listen 127.0.0.1:0"), "detached pid=", "/usage/\n", "serve.log")
	defer func() { _, _ = run("serve", "--stop") }()
	url := regexp.MustCompile(`http://127\.0\.0\.1:\d+/usage/`).FindString(out)
	resp, err := http.Get(url + "api/v1/snapshots")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("%s: %s", url, resp.Status)
	}
	wantError(t, command("serve --demo --detach --listen 127.0.0.1:0"), "already running")
	addr := strings.TrimSuffix(strings.TrimPrefix(url, "http://"), "/usage/")
	if err := os.Rename(pidPath("serve"), pidPath("other")); err != nil {
		t.Fatal(err)
	}
	wantError(t, command("serve --demo --detach --listen "+addr), "address already in use")
	if err := os.Rename(pidPath("other"), pidPath("serve")); err != nil {
		t.Fatal(err)
	}
	want(t, "serve --stop", "stopped agentUsage web dashboard (pid ")
	if resp, err := http.Get(url); err == nil {
		_ = resp.Body.Close()
		t.Error("still serving after --stop")
	}
	want(t, "serve --stop", "is not running")
}

func TestRunningPID(t *testing.T) {
	newHome(t, nil)
	for _, text := range []string{"", "x", "0", "-1", "999999999", strconv.Itoa(os.Getpid())} { // the last is no server
		write(t, pidPath("serve"), text)
		if pid, _ := runningPID("serve"); pid != 0 {
			t.Errorf("%q: running as %d", text, pid)
		}
	}
}

func TestDaemonRuns(t *testing.T) {
	home := newHome(t, nil)
	write(t, config.Path(), `{"auto_detect":false,"accounts":[{"id":"a","provider":"gone"}]}`)
	// The service that earlier versions installed passes a socket.
	daemon := exec.Command(os.Args[0], "daemon", "run", "--socket-path", home+"/sock", "--snapshots-path", home+"/readings.json", "--verbose")
	var logs bytes.Buffer
	daemon.Stderr = &logs
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	defer daemon.Process.Kill()
	for deadline := time.Now().Add(10 * time.Second); !core.FileExists(home + "/readings.json"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no readings")
		}
	}
	want(t, "daemon status", fmt.Sprintf("Running: yes (pid %d, version dev)", daemon.Process.Pid))
	want(t, "doctor", fmt.Sprintf("[ OK ] Daemon Runtime: active (pid: %d, version: dev)", daemon.Process.Pid))
	_ = daemon.Process.Signal(syscall.SIGTERM)
	if err := daemon.Wait(); err != nil || !strings.Contains(logs.String(), "polled a in") {
		t.Errorf("daemon: %v, log:\n%s", err, &logs)
	}
	want(t, "daemon status", "Running: no")
}

func TestDaemonService(t *testing.T) {
	home := newHome(t, map[string]string{
		"systemctl":  `echo "$@" >> "$HOME/calls"; [ ! -e "$HOME/broken" ] || { echo oops; exit 1; }; [ "$2" != status ] || echo active`,
		"journalctl": "echo a log line",
	})
	want(t, "daemon status", "Installed: no", "Running: no", "updated never", "Rerun with --details")
	wantError(t, "daemon install", "a temporary build") // this test
	if err := installDaemon("/opt/agentusage"); err != nil {
		t.Fatal(err)
	}
	unit, err := os.ReadFile(home + "/.config/systemd/user/agentusage-telemetry.service")
	if err != nil || !strings.Contains(string(unit), "\nExecStart=/opt/agentusage daemon run\n") {
		t.Errorf("unit: %s, %v", unit, err)
	}
	write(t, config.SnapshotsPath(), "{}")
	want(t, "daemon status --details", "Installed: yes ("+unitPath()+")", "updated 0s ago", "\nactive\n", "a log line")
	want(t, "daemon uninstall", "daemon service uninstalled")
	want(t, "daemon uninstall", "daemon service uninstalled")
	calls, _ := os.ReadFile(home + "/calls")
	if want := "--user daemon-reload\n--user enable U\n--user restart U\n--user status --no-pager --lines=0 U\n" + strings.Repeat("--user disable --now U\n--user daemon-reload\n", 2); string(calls) != strings.ReplaceAll(want, "U", daemonUnit) {
		t.Errorf("systemctl calls:\n%s", calls)
	}
	if core.FileExists(unitPath()) {
		t.Error("the unit is still there")
	}
	write(t, home+"/broken", "")
	if err := installDaemon("/opt/agentusage"); err == nil || !strings.Contains(err.Error(), "systemctl --user daemon-reload: exit status 1 (oops)") {
		t.Errorf("a failing systemctl: %v", err)
	}
}

func TestLoginAsksForACode(t *testing.T) {
	newHome(t, nil)
	root := NewRootCommand()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(io.Discard)
	root.SetIn(strings.NewReader(""))
	root.SetArgs([]string{"login", "claude"})
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "reading code") || !strings.Contains(out.String(), "https://claude.ai/oauth/authorize?") {
		t.Errorf("login: %v\n%s", err, &out)
	}
	if err := config.SaveOAuthToken("claude-code", config.OAuthToken{AccessToken: "x"}); err != nil {
		t.Fatal(err)
	}
	want(t, "logout claude", "Removed agentusage's sign-in to claude-code")
	wantError(t, "logout claude", "no sign-in of its own")
	if creds, err := config.LoadCredentials(); err != nil || len(creds.OAuth) != 0 {
		t.Errorf("after logout: %v, %v", creds, err)
	}
}
