package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/daemon"
	"github.com/nurulislamz/agentusage/internal/webserve"
)

var removedCommands = []string{
	"blocks",
	"completion",
	"cursor",
	"export",
	"hub",
	"hub-view",
	"integrations",
	"monthly",
	"daily",
	"detect",
	"pricing",
	"session",
	"statusline",
	"telemetry",
	"tmux",
	"version",
	"weekly",
}

var retainedCommands = []string{
	"daemon",
	"doctor",
	"get",
	"help",
	"list",
	"login",
	"logout",
	"serve",
}

var visibleEverydayCommands = []string{"doctor", "get", "list", "serve"}
var visibleAdminCommands = []string{"daemon"}

func TestRootCommands_RemovedCommandsNotPresent(t *testing.T) {
	var commandNames []string
	for _, c := range NewRootCommand().Commands() {
		commandNames = append(commandNames, c.Name())
	}
	for _, removed := range removedCommands {
		if slices.Contains(commandNames, removed) {
			t.Errorf("expected command %q to be removed, but it was present", removed)
		}
	}
}

func TestRootCommands_RetainedCommandsPresent(t *testing.T) {
	var commandNames []string
	for _, c := range NewRootCommand().Commands() {
		commandNames = append(commandNames, c.Name())
	}
	for _, retained := range retainedCommands {
		if !slices.Contains(commandNames, retained) {
			t.Errorf("expected command %q to be present, missing from %v", retained, commandNames)
		}
	}
	if len(commandNames) != len(retainedCommands) {
		t.Errorf("expected %d commands (%v), got %d (%v)", len(retainedCommands), retainedCommands, len(commandNames), commandNames)
	}
}

func TestRootCommands_ExecuteRemovedCommandsReturnError(t *testing.T) {
	for _, removed := range removedCommands {
		t.Run(removed, func(t *testing.T) {
			root := NewRootCommand()
			var out bytes.Buffer
			root.SetOut(&out)
			root.SetErr(&out)
			root.SetArgs([]string{removed})

			err := root.Execute()
			if err == nil || !strings.Contains(err.Error(), "unknown command") {
				t.Fatalf("executing %q: err = %v, want unknown command", removed, err)
			}
		})
	}
}

func TestRootCommands_HelpOutputGroupsAndCompatibility(t *testing.T) {
	root := NewRootCommand()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"--help"})

	if err := root.Execute(); err != nil {
		t.Fatalf("unexpected error running --help: %v", err)
	}
	helpOutput := out.String()
	for _, heading := range []string{"Everyday Commands:", "Advanced Service Administration:"} {
		if !strings.Contains(helpOutput, heading) {
			t.Errorf("missing %q in help output", heading)
		}
	}
	for _, removed := range removedCommands {
		if strings.Contains(helpOutput, "\n  "+removed+" ") {
			t.Errorf("removed command %q found in help output", removed)
		}
	}
	for _, c := range append(visibleEverydayCommands, visibleAdminCommands...) {
		if !strings.Contains(helpOutput, c) {
			t.Errorf("visible command %q missing from help output", c)
		}
	}
}

func TestDoctorCommandExecution(t *testing.T) {
	var buf bytes.Buffer
	runDoctorDiagnostics(&buf)
	output := buf.String()

	for _, want := range []string{"agentUsage Doctor", "[ OK ] System:", "Result:"} {
		if !strings.Contains(output, want) {
			t.Errorf("missing %q in doctor output:\n%s", want, output)
		}
	}
	for _, gone := range []string{"Statusline", "tmux Integration"} {
		if strings.Contains(output, gone) {
			t.Errorf("doctor output should not contain %q", gone)
		}
	}
}

func TestDoctorCheckerFormatting(t *testing.T) {
	var buf bytes.Buffer
	d := &doctorChecker{out: &buf}

	d.ok("check 1: %s", "passed")
	d.info("check 2: %s", "informational")
	d.warn("check 3: %s", "warning")
	d.fail("check 4: %s", "failed")

	if d.okCount != 1 || d.warnCount != 1 || d.failCount != 1 {
		t.Errorf("counts = ok:%d warn:%d fail:%d, want 1/1/1", d.okCount, d.warnCount, d.failCount)
	}
	out := buf.String()
	for _, want := range []string{"[ OK ] check 1: passed", "[INFO] check 2: informational", "[WARN] check 3: warning", "[FAIL] check 4: failed"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
}

func TestFormatFileSize(t *testing.T) {
	for _, tt := range []struct {
		bytes    int64
		expected string
	}{
		{500, "500 B"},
		{1024, "1.0 KB"},
		{1024 * 1024, "1.0 MB"},
		{5 * 1024 * 1024, "5.0 MB"},
	} {
		if got := formatFileSize(tt.bytes); got != tt.expected {
			t.Errorf("formatFileSize(%d) = %q, want %q", tt.bytes, got, tt.expected)
		}
	}
}

func TestDoctorCommand_DetectFlag(t *testing.T) {
	command := newDoctorCommand()
	var buf bytes.Buffer
	command.SetOut(&buf)
	command.SetArgs([]string{"--detect"})

	if err := command.Execute(); err != nil {
		t.Fatalf("unexpected error running doctor --detect: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "Tools detected:") || !strings.Contains(out, "Accounts detected:") {
		t.Errorf("unexpected doctor --detect output:\n%s", out)
	}
}

func TestFindAccount(t *testing.T) {
	accounts := []core.AccountConfig{
		{ID: "antigravity", Provider: "antigravity"},
		{ID: "antigravity-nurulz", Provider: "antigravity"},
		{ID: "cursor-physics", Provider: "cursor"},
		{ID: "codex-work", Provider: "codex"},
	}
	accounts[1].SetHint("box_name", "nurulz")
	accounts[2].SetHint("box_name", "physics")

	for target, want := range map[string]string{
		"antigravity-nurulz": "antigravity-nurulz",
		"ANTIGRAVITY-NURULZ": "antigravity-nurulz",
		"nurulz":             "antigravity-nurulz",
		"physics":            "cursor-physics",
		"agy-nurulz":         "antigravity-nurulz",
		"cursor/physics":     "cursor-physics",
		"agy/nurulz":         "antigravity-nurulz",
	} {
		acct, ok := findAccount(accounts, target)
		if !ok || acct.ID != want {
			t.Errorf("findAccount(%q) = (%q, %v), want %q", target, acct.ID, ok, want)
		}
	}
	if _, ok := findAccount(accounts, "nonexistent-box"); ok {
		t.Error("expected nonexistent-box to return false")
	}
}

func TestBuildGetResponse_FiveHourDefault(t *testing.T) {
	acct := core.AccountConfig{ID: "antigravity-nurulz", Provider: "antigravity"}
	limit, geminiRem, geminiUsed, claudeRem, claudeUsed := 100.0, 85.0, 15.0, 95.0, 5.0
	resetTime := time.Now().UTC().Add(2 * time.Hour)

	snap := core.UsageSnapshot{
		ProviderID: "antigravity",
		AccountID:  "antigravity-nurulz",
		Status:     core.StatusOK,
		Metrics: map[string]core.Metric{
			"quota_gemini_5h": {Limit: &limit, Used: &geminiUsed, Remaining: &geminiRem, Unit: "%", Window: "5h"},
			"quota_claude_5h": {Limit: &limit, Used: &claudeUsed, Remaining: &claudeRem, Unit: "%", Window: "5h"},
		},
		Resets: map[string]time.Time{"quota_gemini_5h": resetTime},
	}

	resp := buildGetResponse(acct, snap, "5h")
	if resp.ID != "antigravity-nurulz" || resp.Window != "5h" {
		t.Fatalf("unexpected header: %+v", resp)
	}
	if resp.Remaining == nil || *resp.Remaining != 85.0 {
		t.Errorf("expected bottleneck remaining 85.0, got %v", resp.Remaining)
	}
	if len(resp.Pools) != 2 || *resp.Pools["gemini_5h"].Remaining != 85.0 || *resp.Pools["claude_5h"].Remaining != 95.0 {
		t.Errorf("unexpected pools: %+v", resp.Pools)
	}
	if resp.ResetsIn == "" || !strings.Contains(resp.ResetsIn, "h") {
		t.Errorf("expected formatted ResetsIn countdown, got %q", resp.ResetsIn)
	}
}

func TestBuildGetResponse_FiveHourDerivesRemainingFromLimit(t *testing.T) {
	limit, used, blockCost := 100.0, 65.0, 0.16
	resetAt := time.Now().Add(2*time.Hour + 30*time.Minute)

	snap := core.UsageSnapshot{
		Status: core.StatusOK,
		Metrics: map[string]core.Metric{
			"usage_five_hour": {Limit: &limit, Used: &used, Unit: "%", Window: "5h"},
			"5h_block_cost":   {Used: &blockCost, Unit: "USD", Window: "22:00 – 03:00"},
		},
		Resets: map[string]time.Time{"usage_five_hour": resetAt},
	}

	resp := buildGetResponse(core.AccountConfig{ID: "claude-code", Provider: "claude_code"}, snap, "5h")
	if resp.Remaining == nil || *resp.Remaining != 35.0 || resp.Unit != "%" {
		t.Fatalf("remaining=%v unit=%q, want 35%%", resp.Remaining, resp.Unit)
	}
	if !strings.HasPrefix(resp.ResetsIn, "2h") {
		t.Errorf("resets_in = %q, want about 2h 30m", resp.ResetsIn)
	}
	if p := resp.Pools["5h_block_cost"]; p.Remaining != nil {
		t.Errorf("5h_block_cost pool remaining = %v, want nil", *p.Remaining)
	}
}

func TestBuildGetResponse_WeeklyWindow(t *testing.T) {
	acct := core.AccountConfig{ID: "antigravity-nurulz", Provider: "antigravity"}
	limit, weeklyRem, weeklyUsed := 100.0, 60.0, 40.0

	snap := core.UsageSnapshot{
		ProviderID: "antigravity",
		AccountID:  "antigravity-nurulz",
		Status:     core.StatusOK,
		Metrics: map[string]core.Metric{
			"quota_gemini_5h":     {Limit: &limit, Window: "5h"},
			"quota_gemini_weekly": {Limit: &limit, Used: &weeklyUsed, Remaining: &weeklyRem, Unit: "%", Window: "7d"},
		},
	}

	resp := buildGetResponse(acct, snap, "weekly")
	if resp.Window != "weekly" || resp.Remaining == nil || *resp.Remaining != 60.0 {
		t.Fatalf("resp = %+v, want weekly 60", resp)
	}
	if _, ok := resp.Pools["gemini_weekly"]; !ok {
		t.Errorf("expected gemini_weekly pool in %+v", resp.Pools)
	}
}

func TestBuildGetResponse_HeadlinePool(t *testing.T) {
	pct := func(used float64) core.Metric {
		limit, rem := 100.0, 100-used
		return core.Metric{Limit: &limit, Used: &used, Remaining: &rem, Unit: "%", Window: "monthly"}
	}
	usd := func(rem float64) core.Metric {
		return core.Metric{Remaining: &rem, Unit: "USD", Window: "monthly"}
	}
	cases := map[string]struct {
		metrics map[string]core.Metric
		want    float64
	}{
		"cursor plan wins":     {map[string]core.Metric{"plan_api_percent_used": pct(29), "plan_auto_percent_used": pct(6), "plan_percent_used": pct(7)}, 93},
		"tightest wins":        {map[string]core.Metric{"a_review": pct(1), "b_main": pct(33)}, 67},
		"mixed units prefer %": {map[string]core.Metric{"a_balance": usd(4.5), "b_quota": pct(20)}, 80},
	}
	for name, tc := range cases {
		snap := core.UsageSnapshot{Status: core.StatusOK, Metrics: tc.metrics}
		resp := buildGetResponse(core.AccountConfig{ID: "x"}, snap, "monthly")
		if resp.Remaining == nil || *resp.Remaining != tc.want {
			t.Errorf("%s: remaining = %v, want %v", name, resp.Remaining, tc.want)
		}
	}
}

func TestFormatDuration(t *testing.T) {
	for _, c := range []struct {
		d    time.Duration
		want string
	}{
		{0, "now"},
		{-5 * time.Minute, "now"},
		{30 * time.Second, "30s"},
		{2*time.Minute + 15*time.Second, "2m 15s"},
		{3*time.Hour + 20*time.Minute, "3h 20m"},
		{26 * time.Hour, "1d 2h"},
	} {
		if got := formatDuration(c.d); got != c.want {
			t.Errorf("formatDuration(%v) = %q, want %q", c.d, got, c.want)
		}
	}
}

type mockDaemonRT func(*http.Request) (*http.Response, error)

func (m mockDaemonRT) RoundTrip(r *http.Request) (*http.Response, error) { return m(r) }

func TestFetchAccountSnapshot_SuccessAndPolling(t *testing.T) {
	pollCount, readModelCount := 0, 0
	expectedSnap := core.UsageSnapshot{ProviderID: "antigravity", AccountID: "antigravity-nurulz", Status: core.StatusOK}

	mockClient := daemon.NewClientWithTransport("/tmp/mock.sock", mockDaemonRT(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/v1/poll":
			pollCount++
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader([]byte(`{"status":"polled"}`))), Header: make(http.Header)}, nil
		case "/v1/read-model":
			readModelCount++
			body, _ := json.Marshal(daemon.ReadModelResponse{Snapshots: map[string]core.UsageSnapshot{"antigravity-nurulz": expectedSnap}})
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header)}, nil
		}
		return &http.Response{StatusCode: http.StatusNotFound}, nil
	}))

	origEnsure := ensureDaemonClientFunc
	ensureDaemonClientFunc = func(context.Context) (*daemon.Client, error) { return mockClient, nil }
	defer func() { ensureDaemonClientFunc = origEnsure }()

	acct := core.AccountConfig{ID: "antigravity-nurulz", Provider: "antigravity"}
	snap, err := fetchAccountSnapshot(context.Background(), acct)
	if err != nil {
		t.Fatalf("fetchAccountSnapshot unexpected error: %v", err)
	}
	if snap.AccountID != "antigravity-nurulz" || pollCount != 1 || readModelCount != 1 {
		t.Errorf("snap=%q poll=%d readModel=%d", snap.AccountID, pollCount, readModelCount)
	}
}

func TestFetchAccountSnapshot_ErrorSemantics(t *testing.T) {
	origEnsure := ensureDaemonClientFunc
	defer func() { ensureDaemonClientFunc = origEnsure }()
	acct := core.AccountConfig{ID: "antigravity-nurulz", Provider: "antigravity"}

	ensureDaemonClientFunc = func(context.Context) (*daemon.Client, error) {
		return nil, errors.New("daemon process failed to start")
	}
	if snap, err := fetchAccountSnapshot(context.Background(), acct); err == nil || snap.Status != "" {
		t.Fatalf("unavailable: snap=%+v err=%v", snap, err)
	}

	mockClientTimeout := daemon.NewClientWithTransport("/tmp/mock.sock", mockDaemonRT(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/v1/poll" {
			time.Sleep(50 * time.Millisecond)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader([]byte(`{}`)))}, nil
	}))
	ensureDaemonClientFunc = func(context.Context) (*daemon.Client, error) { return mockClientTimeout, nil }
	ctxTimeout, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := fetchAccountSnapshot(ctxTimeout, acct); err == nil {
		t.Fatal("expected timeout error")
	}

	mockClientEmpty := daemon.NewClientWithTransport("/tmp/mock.sock", mockDaemonRT(func(*http.Request) (*http.Response, error) {
		body, _ := json.Marshal(daemon.ReadModelResponse{Snapshots: map[string]core.UsageSnapshot{}})
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header)}, nil
	}))
	ensureDaemonClientFunc = func(context.Context) (*daemon.Client, error) { return mockClientEmpty, nil }
	if _, err := fetchAccountSnapshot(context.Background(), acct); err == nil || !strings.Contains(err.Error(), "no usage snapshot found") {
		t.Fatalf("missing snapshot err = %v", err)
	}
}

func TestFixture_GetAndViewAgree(t *testing.T) {
	fixedNow := time.Now().UTC().Truncate(time.Second)
	resetTime := fixedNow.Add(2 * time.Hour)
	limit, used, remaining := 100.0, 15.0, 85.0

	snap := core.UsageSnapshot{
		ProviderID: "antigravity",
		AccountID:  "antigravity-nurulz",
		Status:     core.StatusOK,
		Timestamp:  fixedNow,
		Metrics: map[string]core.Metric{
			"quota_gemini_5h": {Limit: &limit, Used: &used, Remaining: &remaining, Unit: "%", Window: "5h"},
		},
		Resets: map[string]time.Time{"quota_gemini_5h": resetTime},
	}

	acct := core.AccountConfig{ID: "antigravity-nurulz", Provider: "antigravity"}
	getResp := buildGetResponse(acct, snap, "5h")
	if getResp.Remaining == nil || *getResp.Remaining != 85.0 || !strings.EqualFold(getResp.Status, "ok") {
		t.Fatalf("getResp = %+v", getResp)
	}

	srv, err := webserve.NewServer(webserve.Options{
		Now: func() time.Time { return fixedNow },
		Collect: func() (webserve.Envelope, error) {
			return webserve.Envelope{Snapshots: []core.UsageSnapshot{snap}}, nil
		},
	})
	if err != nil {
		t.Fatalf("webserve.NewServer: %v", err)
	}
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/snapshots", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("web serve status = %d", w.Code)
	}
	var env webserve.Envelope
	if err := json.NewDecoder(w.Body).Decode(&env); err != nil {
		t.Fatalf("decode web envelope: %v", err)
	}
	if len(env.Views) != 1 || env.Views[0].AccountID != "antigravity-nurulz" || env.Views[0].Status != core.StatusOK {
		t.Fatalf("web views = %+v", env.Views)
	}
	found := false
	for _, g := range env.Views[0].Gauges {
		if g.Key == "quota_gemini_5h" {
			found = true
			if math.Abs(g.RemainingPercent()-85) > 0.01 {
				t.Errorf("gauge remaining = %v, want 85", g.RemainingPercent())
			}
		}
	}
	if !found {
		t.Errorf("view has no quota_gemini_5h gauge: %+v", env.Views[0].Gauges)
	}
}

func TestBuildListItems_SortingAndFields(t *testing.T) {
	accounts := []core.AccountConfig{
		{ID: "cursor-physics", Provider: "cursor", Auth: "local"},
		{ID: "antigravity-nurulz", Provider: "antigravity", Auth: "local"},
		{ID: "antigravity", Provider: "antigravity", Auth: "local"},
		{ID: "claude-code", Provider: "claude_code", Auth: "local"},
	}

	items := buildListItems(accounts)
	if len(items) != 4 || items[0].ID != "antigravity" || items[1].ID != "antigravity-nurulz" || items[2].Provider != "claude_code" || items[3].Provider != "cursor" {
		t.Fatalf("unexpected sorted items: %+v", items)
	}
}

func TestRunList_Formats(t *testing.T) {
	isolatedListConfig(t)

	var jsonBuf bytes.Buffer
	if err := runList(&jsonBuf, listOptions{Format: "json"}); err != nil {
		t.Fatalf("runList json: %v", err)
	}
	var items []accountListItem
	if err := json.Unmarshal(jsonBuf.Bytes(), &items); err != nil || len(items) == 0 || items[0].ID != "antigravity" {
		t.Fatalf("json items = %+v, err=%v", items, err)
	}

	var quietBuf bytes.Buffer
	if err := runList(&quietBuf, listOptions{IDsOnly: true}); err != nil {
		t.Fatalf("runList quiet: %v", err)
	}
	if strings.TrimSpace(quietBuf.String()) != "antigravity" {
		t.Errorf("quiet output = %q", quietBuf.String())
	}

	var tableBuf bytes.Buffer
	if err := runList(&tableBuf, listOptions{Format: "table"}); err != nil {
		t.Fatalf("runList table: %v", err)
	}
	for _, h := range []string{"ID", "PROVIDER", "STATUS"} {
		if !strings.Contains(tableBuf.String(), h) {
			t.Errorf("table output missing %q", h)
		}
	}

	if err := runList(&bytes.Buffer{}, listOptions{Format: "xml"}); err == nil || !strings.Contains(err.Error(), "unknown format") {
		t.Errorf("invalid format err = %v", err)
	}
}

func isolatedListConfig(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	if err := os.MkdirAll(config.ConfigDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	settings := `{"auto_detect": false, "accounts": [{"id": "antigravity", "provider": "antigravity", "auth": "local"}]}`
	if err := os.WriteFile(filepath.Join(config.ConfigDir(), "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestServeURL(t *testing.T) {
	for in, want := range map[string]string{
		"127.0.0.1:8080": "http://127.0.0.1:8080",
		"localhost:9090": "http://localhost:9090",
		":8080":          "http://127.0.0.1:8080",
		"0.0.0.0:8080":   "http://127.0.0.1:8080",
		"[::1]:8080":     "http://[::1]:8080",
	} {
		if got := serveURL(in); got != want {
			t.Errorf("serveURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNewServeCommandFlags(t *testing.T) {
	command := newServeCommand()
	for _, name := range []string{"listen", "source", "demo", "open", "no-open", "allow-public", "base-path", "detach", "stop"} {
		if command.Flags().Lookup(name) == nil {
			t.Errorf("missing flag --%s", name)
		}
	}
	command.SetArgs([]string{"--detach", "--stop"})
	if err := command.Execute(); err == nil {
		t.Fatal("expected --detach and --stop to be mutually exclusive")
	}
}
