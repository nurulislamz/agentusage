package cmd_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/nurulislamz/agentusage/cmd"
	"github.com/nurulislamz/agentusage/internal/appupdate"
	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/daemon"
	"github.com/nurulislamz/agentusage/internal/tui"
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

var visibleEverydayCommands = []string{
	"doctor",
	"get",
	"list",
	"serve",
}

var visibleAdminCommands = []string{
	"daemon",
}

func TestRootCommands_RemovedCommandsNotPresent(t *testing.T) {
	root := cmd.NewRootCommand()
	commands := root.Commands()

	var commandNames []string
	for _, c := range commands {
		commandNames = append(commandNames, c.Name())
	}

	for _, removed := range removedCommands {
		if slices.Contains(commandNames, removed) {
			t.Errorf("expected command %q to be removed, but it was present in Commands()", removed)
		}
	}
}

func TestRootCommands_RetainedCommandsPresent(t *testing.T) {
	root := cmd.NewRootCommand()
	commands := root.Commands()

	var commandNames []string
	for _, c := range commands {
		commandNames = append(commandNames, c.Name())
	}

	for _, retained := range retainedCommands {
		if !slices.Contains(commandNames, retained) {
			t.Errorf("expected command %q to be present, but it was missing from Commands()", retained)
		}
	}

	if len(commandNames) != len(retainedCommands) {
		t.Errorf("expected exactly %d commands (%v), got %d (%v)",
			len(retainedCommands), retainedCommands, len(commandNames), commandNames)
	}
}

func TestRootCommands_ExecuteRemovedCommandsReturnError(t *testing.T) {
	for _, removed := range removedCommands {
		t.Run(removed, func(t *testing.T) {
			root := cmd.NewRootCommand()
			var out bytes.Buffer
			root.SetOut(&out)
			root.SetErr(&out)
			root.SetArgs([]string{removed})

			err := root.Execute()
			if err == nil {
				t.Fatalf("expected error executing removed command %q, but got nil", removed)
			}
			if !strings.Contains(err.Error(), "unknown command") {
				t.Errorf("expected error message to contain 'unknown command', got: %v", err)
			}
		})
	}
}

func TestRootCommands_HelpOutputGroupsAndCompatibility(t *testing.T) {
	root := cmd.NewRootCommand()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"--help"})

	if err := root.Execute(); err != nil {
		t.Fatalf("unexpected error running --help: %v", err)
	}

	helpOutput := out.String()

	// Verify command group headings exist in help output
	if !strings.Contains(helpOutput, "Everyday Commands:") {
		t.Errorf("expected 'Everyday Commands:' group in help output, got:\n%s", helpOutput)
	}
	if !strings.Contains(helpOutput, "Advanced Service Administration:") {
		t.Errorf("expected 'Advanced Service Administration:' group in help output, got:\n%s", helpOutput)
	}

	// Verify removed commands are not anywhere in help output
	for _, removed := range removedCommands {
		if strings.Contains(helpOutput, "\n  "+removed+" ") {
			t.Errorf("removed command %q found in help output", removed)
		}
	}

	// Verify visible everyday commands are listed
	for _, everyday := range visibleEverydayCommands {
		if !strings.Contains(helpOutput, everyday) {
			t.Errorf("visible everyday command %q not found in help output", everyday)
		}
	}

	// Verify visible admin commands are listed
	for _, admin := range visibleAdminCommands {
		if !strings.Contains(helpOutput, admin) {
			t.Errorf("visible admin command %q not found in help output", admin)
		}
	}
}

func TestRunStartupUpdateCheckSendsMessageOnUpdate(t *testing.T) {
	var gotMsg *tui.AppUpdateMsg
	checkCalled := false

	cmd.RunStartupUpdateCheck(
		context.Background(),
		" v1.2.0 ",
		1200*time.Millisecond,
		false,
		func(_ context.Context, opts appupdate.CheckOptions) (appupdate.Result, error) {
			checkCalled = true
			if opts.CurrentVersion != "v1.2.0" {
				t.Fatalf("opts.CurrentVersion = %q, want v1.2.0", opts.CurrentVersion)
			}
			if opts.Timeout != 1200*time.Millisecond {
				t.Fatalf("opts.Timeout = %v, want 1200ms", opts.Timeout)
			}
			return appupdate.Result{
				UpdateAvailable: true,
				CurrentVersion:  "v1.2.0",
				LatestVersion:   "v1.3.0",
				UpgradeHint:     "brew upgrade nurulislamz/tap/agentusage",
			}, nil
		},
		func(msg tui.AppUpdateMsg) {
			m := msg
			gotMsg = &m
		},
	)

	if !checkCalled {
		t.Fatal("expected check function to be called")
	}
	if gotMsg == nil {
		t.Fatal("expected AppUpdateMsg to be sent")
	}
	if gotMsg.CurrentVersion != "v1.2.0" || gotMsg.LatestVersion != "v1.3.0" {
		t.Fatalf("got message versions = %+v", *gotMsg)
	}
}

func TestRunStartupUpdateCheckNoMessageWhenNoUpdate(t *testing.T) {
	sent := false

	cmd.RunStartupUpdateCheck(
		context.Background(),
		"v1.2.0",
		time.Second,
		false,
		func(_ context.Context, _ appupdate.CheckOptions) (appupdate.Result, error) {
			return appupdate.Result{UpdateAvailable: false}, nil
		},
		func(_ tui.AppUpdateMsg) {
			sent = true
		},
	)

	if sent {
		t.Fatal("did not expect message when no update is available")
	}
}

func TestRunStartupUpdateCheckLogsErrorOnlyInDebug(t *testing.T) {
	prevWriter := log.Writer()
	prevFlags := log.Flags()
	defer log.SetOutput(prevWriter)
	defer log.SetFlags(prevFlags)

	var buf bytes.Buffer
	log.SetOutput(&buf)
	log.SetFlags(0)

	checkErr := errors.New("boom")

	cmd.RunStartupUpdateCheck(
		context.Background(),
		"v1.2.0",
		time.Second,
		false,
		func(_ context.Context, _ appupdate.CheckOptions) (appupdate.Result, error) {
			return appupdate.Result{}, checkErr
		},
		func(_ tui.AppUpdateMsg) {},
	)
	if buf.Len() != 0 {
		t.Fatalf("expected no logs when debug=false, got %q", buf.String())
	}

	cmd.RunStartupUpdateCheck(
		context.Background(),
		"v1.2.0",
		time.Second,
		true,
		func(_ context.Context, _ appupdate.CheckOptions) (appupdate.Result, error) {
			return appupdate.Result{}, checkErr
		},
		func(_ tui.AppUpdateMsg) {},
	)
	if !strings.Contains(buf.String(), "app update check failed: boom") {
		t.Fatalf("expected debug log line, got %q", buf.String())
	}
}

func TestDoctorCommandExecution(t *testing.T) {
	var buf bytes.Buffer
	cmd.RunDoctorDiagnostics(&buf, false)
	output := buf.String()

	if !strings.Contains(output, "agentUsage Doctor") {
		t.Errorf("expected header in doctor output, got:\n%s", output)
	}
	if !strings.Contains(output, "[ OK ] System:") {
		t.Errorf("expected system check in doctor output, got:\n%s", output)
	}
	if !strings.Contains(output, "Result:") {
		t.Errorf("expected result summary in doctor output, got:\n%s", output)
	}
}

func TestDoctorCheckerFormatting(t *testing.T) {
	var buf bytes.Buffer
	d := &cmd.DoctorChecker{Out: &buf}

	d.OK("check 1: %s", "passed")
	d.Info("check 2: %s", "informational")
	d.Warn("check 3: %s", "warning")
	d.Fail("check 4: %s", "failed")

	if d.OKCount != 1 {
		t.Errorf("expected okCount=1, got %d", d.OKCount)
	}
	if d.WarnCount != 1 {
		t.Errorf("expected warnCount=1, got %d", d.WarnCount)
	}
	if d.FailCount != 1 {
		t.Errorf("expected failCount=1, got %d", d.FailCount)
	}

	out := buf.String()
	if !strings.Contains(out, "[ OK ] check 1: passed") {
		t.Errorf("missing [ OK ] format: %s", out)
	}
	if !strings.Contains(out, "[INFO] check 2: informational") {
		t.Errorf("missing [INFO] format: %s", out)
	}
	if !strings.Contains(out, "[WARN] check 3: warning") {
		t.Errorf("missing [WARN] format: %s", out)
	}
	if !strings.Contains(out, "[FAIL] check 4: failed") {
		t.Errorf("missing [FAIL] format: %s", out)
	}
}

func TestFormatFileSize(t *testing.T) {
	tests := []struct {
		bytes    int64
		expected string
	}{
		{500, "500 B"},
		{1024, "1.0 KB"},
		{1024 * 1024, "1.0 MB"},
		{5 * 1024 * 1024, "5.0 MB"},
	}

	for _, tt := range tests {
		got := cmd.FormatFileSize(tt.bytes)
		if got != tt.expected {
			t.Errorf("formatFileSize(%d) = %q, expected %q", tt.bytes, got, tt.expected)
		}
	}
}

func TestDoctorDiagnostics_DoesNotCheckStatuslineOrTmux(t *testing.T) {
	var buf bytes.Buffer
	cmd.RunDoctorDiagnostics(&buf, false)
	output := buf.String()

	if strings.Contains(output, "Statusline") {
		t.Errorf("doctor output should not contain Statusline check, got:\n%s", output)
	}
	if strings.Contains(output, "tmux Integration") {
		t.Errorf("doctor output should not contain tmux Integration check, got:\n%s", output)
	}
}

func TestDoctorCommand_DetectFlag(t *testing.T) {
	command := cmd.NewDoctorCommand()
	var buf bytes.Buffer
	command.SetOut(&buf)
	command.SetArgs([]string{"--detect"})

	if err := command.Execute(); err != nil {
		t.Fatalf("unexpected error running doctor --detect: %v", err)
	}

	out := buf.String()
	if !strings.Contains(out, "Tools detected:") {
		t.Errorf("expected 'Tools detected:' in doctor --detect output, got:\n%s", out)
	}
	if !strings.Contains(out, "Accounts detected:") {
		t.Errorf("expected 'Accounts detected:' in doctor --detect output, got:\n%s", out)
	}
}

func TestFindAccount(t *testing.T) {
	accounts := []core.AccountConfig{
		{ID: "antigravity", Provider: "antigravity"},
		{ID: "antigravity-nurulz", Provider: "antigravity"},
		{ID: "cursor-physics", Provider: "cursor"},
		{ID: "opencode-mohammed", Provider: "opencode"},
	}
	accounts[1].SetHint("box_name", "nurulz")
	accounts[2].SetHint("box_name", "physics")

	// 1. Exact ID
	acct, ok := cmd.FindAccount(accounts, "antigravity-nurulz")
	if !ok || acct.ID != "antigravity-nurulz" {
		t.Errorf("expected to find antigravity-nurulz, got %+v, ok=%v", acct, ok)
	}

	// 2. Case-insensitive exact ID
	acct, ok = cmd.FindAccount(accounts, "ANTIGRAVITY-NURULZ")
	if !ok || acct.ID != "antigravity-nurulz" {
		t.Errorf("expected case-insensitive match, got %+v, ok=%v", acct, ok)
	}

	// 3. Antigravity box name match (nurulz -> antigravity-nurulz)
	acct, ok = cmd.FindAccount(accounts, "nurulz")
	if !ok || acct.ID != "antigravity-nurulz" {
		t.Errorf("expected box name nurulz to resolve to antigravity-nurulz, got %+v, ok=%v", acct, ok)
	}

	// 4. Cursor box name match (physics -> cursor-physics)
	acct, ok = cmd.FindAccount(accounts, "physics")
	if !ok || acct.ID != "cursor-physics" {
		t.Errorf("expected physics to resolve to cursor-physics, got %+v, ok=%v", acct, ok)
	}

	// 5. Antigravity agy- prefix alias (agy-nurulz -> antigravity-nurulz)
	acct, ok = cmd.FindAccount(accounts, "agy-nurulz")
	if !ok || acct.ID != "antigravity-nurulz" {
		t.Errorf("expected agy-nurulz to resolve to antigravity-nurulz, got %+v, ok=%v", acct, ok)
	}

	// 6. Delimiter aliases with slash (cursor/physics -> cursor-physics, agy/nurulz -> antigravity-nurulz)
	acct, ok = cmd.FindAccount(accounts, "cursor/physics")
	if !ok || acct.ID != "cursor-physics" {
		t.Errorf("expected cursor/physics to resolve to cursor-physics, got %+v, ok=%v", acct, ok)
	}
	acct, ok = cmd.FindAccount(accounts, "agy/nurulz")
	if !ok || acct.ID != "antigravity-nurulz" {
		t.Errorf("expected agy/nurulz to resolve to antigravity-nurulz, got %+v, ok=%v", acct, ok)
	}

	// 7. Unknown account
	_, ok = cmd.FindAccount(accounts, "nonexistent-box")
	if ok {
		t.Error("expected nonexistent-box to return false")
	}
}

func TestBuildGetResponse_FiveHourDefault(t *testing.T) {
	acct := core.AccountConfig{
		ID:       "antigravity-nurulz",
		Provider: "antigravity",
	}

	limit := 100.0
	geminiRemaining := 85.0
	geminiUsed := 15.0
	claudeRemaining := 95.0
	claudeUsed := 5.0

	resetTime := time.Now().UTC().Add(2 * time.Hour)

	snap := core.UsageSnapshot{
		ProviderID: "antigravity",
		AccountID:  "antigravity-nurulz",
		Status:     core.StatusOK,
		Metrics: map[string]core.Metric{
			"quota_gemini_5h": {
				Limit:     &limit,
				Used:      &geminiUsed,
				Remaining: &geminiRemaining,
				Unit:      "%",
				Window:    "5h",
			},
			"quota_claude_5h": {
				Limit:     &limit,
				Used:      &claudeUsed,
				Remaining: &claudeRemaining,
				Unit:      "%",
				Window:    "5h",
			},
		},
		Resets: map[string]time.Time{
			"quota_gemini_5h": resetTime,
		},
	}

	resp := cmd.BuildGetResponse(acct, snap, "5h")

	if resp.ID != "antigravity-nurulz" {
		t.Errorf("expected ID antigravity-nurulz, got %s", resp.ID)
	}
	if resp.Window != "5h" {
		t.Errorf("expected Window 5h, got %s", resp.Window)
	}
	if resp.Remaining == nil || *resp.Remaining != 85.0 {
		t.Errorf("expected bottleneck remaining 85.0, got %v", resp.Remaining)
	}
	if len(resp.Pools) != 2 {
		t.Fatalf("expected 2 pools, got %d", len(resp.Pools))
	}
	if p, ok := resp.Pools["gemini_5h"]; !ok || *p.Remaining != 85.0 {
		t.Errorf("expected gemini_5h pool with 85.0 remaining, got %+v", p)
	}
	if p, ok := resp.Pools["claude_5h"]; !ok || *p.Remaining != 95.0 {
		t.Errorf("expected claude_5h pool with 95.0 remaining, got %+v", p)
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

	resp := cmd.BuildGetResponse(core.AccountConfig{ID: "claude-code", Provider: "claude_code"}, snap, "5h")

	if resp.Remaining == nil || *resp.Remaining != 35.0 {
		t.Fatalf("remaining = %v, want 35", resp.Remaining)
	}
	if resp.Unit != "%" {
		t.Errorf("unit = %q, want %%", resp.Unit)
	}
	if !strings.HasPrefix(resp.ResetsIn, "2h") {
		t.Errorf("resets_in = %q, want about 2h 30m", resp.ResetsIn)
	}
	if p := resp.Pools["usage_five_hour"]; p.Remaining == nil || *p.Remaining != 35.0 {
		t.Errorf("usage_five_hour pool remaining = %v, want 35", p.Remaining)
	}
	if p := resp.Pools["5h_block_cost"]; p.Remaining != nil {
		t.Errorf("5h_block_cost pool remaining = %v, want nil", *p.Remaining)
	}
}

func TestBuildGetResponse_WeeklyWindow(t *testing.T) {
	acct := core.AccountConfig{
		ID:       "antigravity-nurulz",
		Provider: "antigravity",
	}

	limit := 100.0
	geminiWeeklyRem := 60.0
	geminiWeeklyUsed := 40.0

	snap := core.UsageSnapshot{
		ProviderID: "antigravity",
		AccountID:  "antigravity-nurulz",
		Status:     core.StatusOK,
		Metrics: map[string]core.Metric{
			"quota_gemini_5h": {
				Limit:  &limit,
				Window: "5h",
			},
			"quota_gemini_weekly": {
				Limit:     &limit,
				Used:      &geminiWeeklyUsed,
				Remaining: &geminiWeeklyRem,
				Unit:      "%",
				Window:    "7d",
			},
		},
	}

	resp := cmd.BuildGetResponse(acct, snap, "weekly")

	if resp.Window != "weekly" {
		t.Errorf("expected Window weekly, got %s", resp.Window)
	}
	if resp.Remaining == nil || *resp.Remaining != 60.0 {
		t.Errorf("expected remaining 60.0, got %v", resp.Remaining)
	}
	if _, ok := resp.Pools["gemini_weekly"]; !ok {
		t.Errorf("expected gemini_weekly pool in response: %+v", resp.Pools)
	}
}

func TestFormatDuration(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{0, "now"},
		{-5 * time.Minute, "now"},
		{30 * time.Second, "30s"},
		{2*time.Minute + 15*time.Second, "2m 15s"},
		{3*time.Hour + 20*time.Minute, "3h 20m"},
		{26 * time.Hour, "1d 2h"},
	}

	for _, c := range cases {
		got := cmd.FormatDuration(c.d)
		if got != c.want {
			t.Errorf("formatDuration(%v) = %q, want %q", c.d, got, c.want)
		}
	}
}

func TestFetchAccountSnapshot_SuccessAndPolling(t *testing.T) {
	pollCount := 0
	readModelCount := 0
	expectedSnap := core.UsageSnapshot{
		ProviderID: "antigravity",
		AccountID:  "antigravity-nurulz",
		Status:     core.StatusOK,
	}

	mockClient := daemon.NewMockClient("/tmp/mock.sock", mockDaemonRT(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/v1/poll" {
			pollCount++
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader([]byte(`{"status":"polled"}`))),
				Header:     make(http.Header),
			}, nil
		}
		if req.URL.Path == "/v1/read-model" {
			readModelCount++
			resp := daemon.ReadModelResponse{
				Snapshots: map[string]core.UsageSnapshot{
					"antigravity-nurulz": expectedSnap,
				},
			}
			body, _ := json.Marshal(resp)
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader(body)),
				Header:     make(http.Header),
			}, nil
		}
		return &http.Response{StatusCode: http.StatusNotFound}, nil
	}))

	origEnsure := cmd.EnsureDaemonClientFunc
	cmd.EnsureDaemonClientFunc = func(ctx context.Context) (*daemon.Client, error) {
		return mockClient, nil
	}
	defer func() { cmd.EnsureDaemonClientFunc = origEnsure }()

	acct := core.AccountConfig{ID: "antigravity-nurulz", Provider: "antigravity"}

	snap, err := cmd.FetchAccountSnapshot(context.Background(), acct)
	if err != nil {
		t.Fatalf("fetchAccountSnapshot unexpected error: %v", err)
	}
	if snap.AccountID != "antigravity-nurulz" {
		t.Errorf("snap.AccountID = %q, want antigravity-nurulz", snap.AccountID)
	}
	if pollCount != 1 {
		t.Errorf("pollCount = %d, want 1", pollCount)
	}
	if readModelCount != 1 {
		t.Errorf("readModelCount = %d, want 1", readModelCount)
	}
}

func TestFetchAccountSnapshot_ErrorSemantics(t *testing.T) {
	origEnsure := cmd.EnsureDaemonClientFunc
	defer func() { cmd.EnsureDaemonClientFunc = origEnsure }()

	acct := core.AccountConfig{ID: "antigravity-nurulz", Provider: "antigravity"}

	// 1. Daemon unavailable must error and NOT return zero quota
	cmd.EnsureDaemonClientFunc = func(ctx context.Context) (*daemon.Client, error) {
		return nil, errors.New("daemon process failed to start")
	}
	snap, err := cmd.FetchAccountSnapshot(context.Background(), acct)
	if err == nil {
		t.Fatal("expected error when daemon is unavailable, got nil")
	}
	if snap.Status != "" {
		t.Errorf("expected empty snapshot status on error, got %v", snap.Status)
	}

	// 2. Context deadline exceeded during poll wait
	mockClientTimeout := daemon.NewMockClient("/tmp/mock.sock", mockDaemonRT(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/v1/poll" {
			time.Sleep(50 * time.Millisecond)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader([]byte(`{}`)))}, nil
	}))
	cmd.EnsureDaemonClientFunc = func(ctx context.Context) (*daemon.Client, error) {
		return mockClientTimeout, nil
	}
	ctxTimeout, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	_, err = cmd.FetchAccountSnapshot(ctxTimeout, acct)
	if err == nil {
		t.Fatal("expected timeout error, got nil")
	}

	// 3. Account missing from read-model snapshots
	mockClientEmpty := daemon.NewMockClient("/tmp/mock.sock", mockDaemonRT(func(req *http.Request) (*http.Response, error) {
		resp := daemon.ReadModelResponse{
			Snapshots: map[string]core.UsageSnapshot{},
		}
		body, _ := json.Marshal(resp)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(bytes.NewReader(body)),
			Header:     make(http.Header),
		}, nil
	}))
	cmd.EnsureDaemonClientFunc = func(ctx context.Context) (*daemon.Client, error) {
		return mockClientEmpty, nil
	}
	_, err = cmd.FetchAccountSnapshot(context.Background(), acct)
	if err == nil {
		t.Fatal("expected error when account missing from snapshots")
	}
	if !strings.Contains(err.Error(), "no usage snapshot found") {
		t.Errorf("error = %q, want 'no usage snapshot found'", err.Error())
	}
}

func TestFixture_GetAndViewAgree(t *testing.T) {
	fixedNow := time.Now().UTC().Truncate(time.Second)
	resetTime := fixedNow.Add(2 * time.Hour)
	limit := 100.0
	used := 15.0
	remaining := 85.0

	snap := core.UsageSnapshot{
		ProviderID: "antigravity",
		AccountID:  "antigravity-nurulz",
		Status:     core.StatusOK,
		Timestamp:  fixedNow,
		Metrics: map[string]core.Metric{
			"quota_gemini_5h": {
				Limit:     &limit,
				Used:      &used,
				Remaining: &remaining,
				Unit:      "%",
				Window:    "5h",
			},
		},
		Resets: map[string]time.Time{
			"quota_gemini_5h": resetTime,
		},
	}

	acct := core.AccountConfig{
		ID:       "antigravity-nurulz",
		Provider: "antigravity",
	}

	// 1. Presentation: get command JSON response
	getResp := cmd.BuildGetResponse(acct, snap, "5h")
	if getResp.Remaining == nil || *getResp.Remaining != 85.0 {
		t.Fatalf("get remaining = %v, want 85.0", getResp.Remaining)
	}
	if !strings.EqualFold(getResp.Status, "ok") {
		t.Fatalf("get status = %q, want ok", getResp.Status)
	}
	if getResp.ResetsIn == "" || (!strings.Contains(getResp.ResetsIn, "2h") && !strings.Contains(getResp.ResetsIn, "1h")) {
		t.Fatalf("get resets_in = %q, want approx 2h countdown", getResp.ResetsIn)
	}

	// 2. Presentation: webserve envelope
	opts := webserve.Options{
		Theme: "Deep Space",
		Now:   func() time.Time { return fixedNow },
		Collect: func() (webserve.Envelope, error) {
			return webserve.Envelope{
				Snapshots: []core.UsageSnapshot{snap},
			}, nil
		},
	}
	srv, err := webserve.NewServer(opts)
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
	if len(env.Views) != 1 {
		t.Fatalf("web views count = %d, want 1", len(env.Views))
	}
	webView := env.Views[0]
	if webView.AccountID != "antigravity-nurulz" {
		t.Errorf("web account ID = %q, want antigravity-nurulz", webView.AccountID)
	}

	// 3. The same view model drives the TUI, so checking it covers both.
	found := false
	for _, g := range webView.Gauges {
		if g.Key == "quota_gemini_5h" {
			found = true
			if math.Abs(g.RemainingPercent()-85) > 0.01 {
				t.Errorf("gauge remaining = %v, want 85", g.RemainingPercent())
			}
		}
	}
	if !found {
		t.Errorf("view has no quota_gemini_5h gauge: %+v", webView.Gauges)
	}
	if webView.Status != core.StatusOK {
		t.Errorf("view status = %v, want OK", webView.Status)
	}
}

func TestBuildListItems_SortingAndFields(t *testing.T) {
	accounts := []core.AccountConfig{
		{ID: "cursor-physics", Provider: "cursor", Auth: "local"},
		{ID: "antigravity-nurulz", Provider: "antigravity", Auth: "local"},
		{ID: "antigravity", Provider: "antigravity", Auth: "local"},
		{ID: "claude-code", Provider: "claude_code", Auth: "local"},
	}

	items := cmd.BuildListItems(accounts)
	if len(items) != 4 {
		t.Fatalf("expected 4 items, got %d", len(items))
	}

	// Providers should be sorted alphabetically, then IDs
	if items[0].Provider != "antigravity" || items[0].ID != "antigravity" {
		t.Errorf("expected first item to be antigravity/antigravity, got %s/%s", items[0].Provider, items[0].ID)
	}
	if items[1].Provider != "antigravity" || items[1].ID != "antigravity-nurulz" {
		t.Errorf("expected second item to be antigravity/antigravity-nurulz, got %s/%s", items[1].Provider, items[1].ID)
	}
	if items[2].Provider != "claude_code" {
		t.Errorf("expected third item provider claude_code, got %s", items[2].Provider)
	}
	if items[3].Provider != "cursor" {
		t.Errorf("expected fourth item provider cursor, got %s", items[3].Provider)
	}
}

func TestRunList_JSONOutput(t *testing.T) {
	isolatedListConfig(t)
	var buf bytes.Buffer
	opts := cmd.ListOptions{Format: "json"}

	if err := cmd.RunList(&buf, opts); err != nil {
		t.Fatalf("runList error: %v", err)
	}

	var items []cmd.AccountListItem
	if err := json.Unmarshal(buf.Bytes(), &items); err != nil {
		t.Fatalf("failed to decode JSON output: %v\noutput:\n%s", err, buf.String())
	}

	if len(items) == 0 {
		t.Fatal("expected at least one account item in JSON output")
	}

	foundAntigravity := false
	for _, it := range items {
		if strings.HasPrefix(it.ID, "antigravity") {
			foundAntigravity = true
			break
		}
	}
	if !foundAntigravity {
		t.Errorf("expected antigravity account in items, got: %+v", items)
	}
}

func TestRunList_QuietIDsOnly(t *testing.T) {
	isolatedListConfig(t)
	var buf bytes.Buffer
	opts := cmd.ListOptions{IDsOnly: true}

	if err := cmd.RunList(&buf, opts); err != nil {
		t.Fatalf("runList error: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) == 0 {
		t.Fatal("expected at least one ID line")
	}

	for _, line := range lines {
		if strings.Contains(line, "\t") || strings.Contains(line, " ") {
			t.Errorf("expected ID line without spaces/tabs, got %q", line)
		}
	}
}

func TestRunList_TableOutput(t *testing.T) {
	isolatedListConfig(t)
	var buf bytes.Buffer
	opts := cmd.ListOptions{Format: "table"}

	if err := cmd.RunList(&buf, opts); err != nil {
		t.Fatalf("runList error: %v", err)
	}

	out := buf.String()
	if !strings.Contains(out, "ID") || !strings.Contains(out, "PROVIDER") || !strings.Contains(out, "STATUS") {
		t.Errorf("missing expected table headers in output:\n%s", out)
	}
}

func TestRunList_InvalidFormat(t *testing.T) {
	isolatedListConfig(t)
	var buf bytes.Buffer
	opts := cmd.ListOptions{Format: "xml"}

	err := cmd.RunList(&buf, opts)
	if err == nil {
		t.Fatal("expected error for invalid format, got nil")
	}
	if !strings.Contains(err.Error(), "unknown format") {
		t.Errorf("unexpected error message: %v", err)
	}
}

// isolatedListConfig points HOME (APPDATA on Windows) at a temp dir holding a
// settings.json with one antigravity account and auto-detect off, so RunList
// neither depends on nor rewrites the real config.
func isolatedListConfig(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", home)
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
	cases := map[string]string{
		"127.0.0.1:8080": "http://127.0.0.1:8080",
		"localhost:9090": "http://localhost:9090",
		":8080":          "http://127.0.0.1:8080",
		"0.0.0.0:8080":   "http://127.0.0.1:8080",
		"[::1]:8080":     "http://[::1]:8080",
	}
	for in, want := range cases {
		if got := cmd.ServeURL(in); got != want {
			t.Errorf("serveURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNewServeCommandFlags(t *testing.T) {
	command := cmd.NewServeCommand()
	for _, name := range []string{"listen", "source", "demo", "open", "no-open", "allow-public", "base-path", "detach", "stop"} {
		if command.Flags().Lookup(name) == nil {
			t.Errorf("missing flag --%s", name)
		}
	}
}

func TestServeDetachStopMutuallyExclusive(t *testing.T) {
	command := cmd.NewServeCommand()
	command.SetArgs([]string{"--detach", "--stop"})
	if err := command.Execute(); err == nil {
		t.Fatal("expected --detach and --stop to be mutually exclusive")
	}
}

type mockDaemonRT func(*http.Request) (*http.Response, error)

func (m mockDaemonRT) RoundTrip(r *http.Request) (*http.Response, error) {
	return m(r)
}

func TestSnapshotDispatcher_DispatchSendsSnapshotsMsg(t *testing.T) {
	msgCh := make(chan tui.SnapshotsMsg, 10)

	d := &cmd.SnapshotDispatcher{
		SendMsg: func(msg tea.Msg) {
			if sMsg, ok := msg.(tui.SnapshotsMsg); ok {
				msgCh <- sMsg
			}
		},
	}

	frame := daemon.SnapshotFrame{
		Snapshots: map[string]core.UsageSnapshot{
			"test-1": {ProviderID: "test", AccountID: "test-1", Message: "base"},
		},
	}

	d.Dispatch(frame)

	select {
	case msg := <-msgCh:
		if msg.RequestID == 0 {
			t.Error("expected non-zero RequestID")
		}
		if msg.Snapshots["test-1"].Message != "base" {
			t.Fatalf("dispatch message = %q, want base", msg.Snapshots["test-1"].Message)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for dispatch message")
	}
}

func TestSnapshotDispatcher_RefreshRoutesThroughViewRuntime(t *testing.T) {
	msgCh := make(chan tui.SnapshotsMsg, 10)

	d := &cmd.SnapshotDispatcher{
		SendMsg: func(msg tea.Msg) {
			if sMsg, ok := msg.(tui.SnapshotsMsg); ok {
				msgCh <- sMsg
			}
		},
	}

	pollCount := 0
	readModelCount := 0
	mockClient := daemon.NewMockClient("/tmp/mock.sock", mockDaemonRT(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/v1/poll" {
			pollCount++
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader([]byte(`{"status":"polled"}`))),
				Header:     make(http.Header),
			}, nil
		}
		if req.URL.Path == "/v1/read-model" {
			readModelCount++
			resp := daemon.ReadModelResponse{
				Snapshots: map[string]core.UsageSnapshot{
					"acct-refreshed": {
						ProviderID: "prov",
						AccountID:  "acct-refreshed",
						Status:     core.StatusOK,
					},
				},
			}
			body, _ := json.Marshal(resp)
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader(body)),
				Header:     make(http.Header),
			}, nil
		}
		return &http.Response{StatusCode: http.StatusNotFound}, nil
	}))

	rt := daemon.NewViewRuntime(nil, "/tmp/mock.sock", false)
	rt.SetClient(mockClient)

	reqID := d.Refresh(context.Background(), rt, tui.RefreshRequest{})
	if reqID == 0 {
		t.Fatal("expected non-zero requestID returned by refresh")
	}

	select {
	case msg := <-msgCh:
		if msg.RequestID != reqID {
			t.Errorf("msg.RequestID = %d, want %d", msg.RequestID, reqID)
		}
		if _, ok := msg.Snapshots["acct-refreshed"]; !ok {
			t.Fatalf("expected acct-refreshed in snapshots: %+v", msg.Snapshots)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for refresh SnapshotsMsg")
	}

	if pollCount != 1 {
		t.Errorf("pollCount = %d, want 1", pollCount)
	}
	if readModelCount != 1 {
		t.Errorf("readModelCount = %d, want 1", readModelCount)
	}
}
