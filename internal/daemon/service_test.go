package daemon

import (
	"context"
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nurulislamz/agentusage/internal/config"
)

func TestLastErrorLine_ReturnsMostRecentError(t *testing.T) {
	tmp := t.TempDir()
	logPath := filepath.Join(tmp, "daemon.stderr.log")
	content := strings.Join([]string{
		"hint: missing integration",
		"Error: telemetry daemon already running on socket /tmp/agentusage.sock",
		"Usage:",
		"Error: open daemon telemetry store: telemetry: opening DB: permission denied",
		"tail line",
	}, "\n")
	if err := os.WriteFile(logPath, []byte(content), 0o644); err != nil {
		t.Fatalf("write log: %v", err)
	}

	got := LastErrorLine(logPath)
	want := "open daemon telemetry store: telemetry: opening DB: permission denied"
	if got != want {
		t.Fatalf("LastErrorLine() = %q, want %q", got, want)
	}

	// Non-matching log
	noErrPath := filepath.Join(tmp, "clean.log")
	_ = os.WriteFile(noErrPath, []byte("all good\ninfo: started"), 0o644)
	if got := LastErrorLine(noErrPath); got != "" {
		t.Errorf("LastErrorLine() on clean log = %q, want empty", got)
	}

	// Missing file
	if got := LastErrorLine(filepath.Join(tmp, "missing.log")); got != "" {
		t.Errorf("LastErrorLine() on missing file = %q, want empty", got)
	}
}

func TestServiceManager_PathsAndHints(t *testing.T) {
	tempState := t.TempDir()

	kinds := []struct {
		kind        string
		wantSupport bool
		wantHintSub string
	}{
		{"darwin", true, "launchctl"},
		{"linux", true, "systemctl"},
		{"windows", true, "schtasks"},
		{"other", false, ""},
	}

	for _, tc := range kinds {
		t.Run(tc.kind, func(t *testing.T) {
			m := ServiceManager{
				Kind:       tc.kind,
				stateDir:   tempState,
				socketPath: "/tmp/test.sock",
			}
			if got := m.IsSupported(); got != tc.wantSupport {
				t.Errorf("IsSupported() = %v, want %v", got, tc.wantSupport)
			}
			hint := m.StatusHint()
			if tc.wantHintSub != "" && !strings.Contains(hint, tc.wantHintSub) {
				t.Errorf("StatusHint() = %q, want containing %q", hint, tc.wantHintSub)
			}
			if tc.wantHintSub == "" && hint != "" {
				t.Errorf("StatusHint() for unsupported = %q, want empty", hint)
			}
			if !strings.HasSuffix(m.StdoutLogPath(), "daemon.stdout.log") {
				t.Errorf("StdoutLogPath() = %q", m.StdoutLogPath())
			}
			if !strings.HasSuffix(m.StderrLogPath(), "daemon.stderr.log") {
				t.Errorf("StderrLogPath() = %q", m.StderrLogPath())
			}
			if !strings.HasSuffix(m.EnvFilePath(), "daemon.env") {
				t.Errorf("EnvFilePath() = %q", m.EnvFilePath())
			}
		})
	}

	// Empty stateDir returns empty paths
	mEmpty := ServiceManager{}
	if mEmpty.StdoutLogPath() != "" || mEmpty.StderrLogPath() != "" || mEmpty.EnvFilePath() != "" {
		t.Errorf("expected empty paths when stateDir is empty, got stdout=%q", mEmpty.StdoutLogPath())
	}
}

func TestServiceHelpers_YesNo_ValueOrNA(t *testing.T) {
	if got := yesNo(true); got != "yes" {
		t.Errorf("yesNo(true) = %q, want 'yes'", got)
	}
	if got := yesNo(false); got != "no" {
		t.Errorf("yesNo(false) = %q, want 'no'", got)
	}
	if got := valueOrNA(""); got != "n/a" {
		t.Errorf("valueOrNA(\"\") = %q, want 'n/a'", got)
	}
	if got := valueOrNA("  "); got != "n/a" {
		t.Errorf("valueOrNA(\"  \") = %q, want 'n/a'", got)
	}
	if got := valueOrNA("val"); got != "val" {
		t.Errorf("valueOrNA(\"val\") = %q, want 'val'", got)
	}
}

func TestIsTransientExecutablePath(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{"", true},
		{"   ", true},
		{"/tmp/go-build1234/exe/main", true},
		{"/home/user/.cache/go-build/e9/something/agentusage", true},
		{"/home/user/.cache/go-build/agentusage", true},
		{"/usr/local/bin/agentusage", false},
		{"/home/user/bin/agentusage", false},
	}

	for _, tc := range cases {
		if got := isTransientExecutablePath(tc.path); got != tc.want {
			t.Errorf("isTransientExecutablePath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestResolveStableExecutable(t *testing.T) {
	t.Run("returns non-transient path unchanged", func(t *testing.T) {
		got := ResolveStableExecutable("/usr/local/bin/agentusage")
		if got != "/usr/local/bin/agentusage" {
			t.Errorf("got %q, want /usr/local/bin/agentusage", got)
		}
	})

	t.Run("resolves local bin/agentusage when current path is transient", func(t *testing.T) {
		transientPath := "/tmp/go-build1234/exe/agentusage"
		got := ResolveStableExecutable(transientPath)
		if isTransientExecutablePath(got) {
			t.Errorf("expected ResolveStableExecutable to resolve stable path, got transient %q", got)
		}
		if !strings.HasSuffix(got, "agentusage") && !strings.HasSuffix(got, "agentusage.exe") {
			t.Errorf("expected resolved path to end with agentusage, got %q", got)
		}
	})
}

func TestNewServiceManagerWithExecutable(t *testing.T) {
	mgr, err := NewServiceManagerWithExecutable("/tmp/test.sock", "/usr/local/bin/agentusage")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if mgr.exePath != "/usr/local/bin/agentusage" {
		t.Errorf("got exePath %q, want /usr/local/bin/agentusage", mgr.exePath)
	}
	if mgr.socketPath != "/tmp/test.sock" {
		t.Errorf("got socketPath %q, want /tmp/test.sock", mgr.socketPath)
	}
}

func TestParseLSOFFirstRecord(t *testing.T) {
	out := "p4321\nckooky\nn/tmp/agentusage.sock\n"
	got := parseLSOFFirstRecord(out)
	want := "pid=4321 command=kooky socket=/tmp/agentusage.sock"
	if got != want {
		t.Errorf("parseLSOFFirstRecord = %q, want %q", got, want)
	}

	// Partial output
	partial := "p9999\n"
	if got := parseLSOFFirstRecord(partial); got != "pid=9999" {
		t.Errorf("parseLSOFFirstRecord(partial) = %q, want 'pid=9999'", got)
	}

	// Empty output
	if got := parseLSOFFirstRecord(""); got != "" {
		t.Errorf("parseLSOFFirstRecord(\"\") = %q, want empty", got)
	}
}

func TestWriteServiceEnvFile_And_CurrentServiceEnvSnapshot(t *testing.T) {
	tempDir := t.TempDir()
	envPath := filepath.Join(tempDir, "daemon.env")

	envMap := map[string]string{
		"OPENAI_API_KEY":       "sk-test-12345",
		"AGENTUSAGE_DEBUG":     "1",
		"AGENTUSAGE_HUB_TOKEN": "hub-token-xyz",
	}

	if err := writeServiceEnvFile(envPath, envMap); err != nil {
		t.Fatalf("writeServiceEnvFile: %v", err)
	}

	content, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatalf("read env file: %v", err)
	}
	sContent := string(content)
	if !strings.Contains(sContent, `OPENAI_API_KEY="sk-test-12345"`) {
		t.Errorf("missing OPENAI_API_KEY in env file: %s", sContent)
	}
	if !strings.Contains(sContent, `AGENTUSAGE_DEBUG="1"`) {
		t.Errorf("missing AGENTUSAGE_DEBUG in env file: %s", sContent)
	}

	// Calling with empty path is safe no-op
	if err := writeServiceEnvFile("", envMap); err != nil {
		t.Errorf("writeServiceEnvFile with empty path returned err: %v", err)
	}

	// currentServiceEnvSnapshot returns map of set vars
	t.Setenv("OPENAI_API_KEY", "snapshot-test")
	defer os.Unsetenv("OPENAI_API_KEY")
	snap := currentServiceEnvSnapshot()
	if snap["OPENAI_API_KEY"] != "snapshot-test" {
		t.Errorf("currentServiceEnvSnapshot() missing set key: %+v", snap)
	}
}

func TestServiceStatus_Diagnostics(t *testing.T) {
	ctx := context.Background()

	// 1. Not running / offline socket with details=false
	err := ServiceStatus(ctx, "/tmp/nonexistent_test.sock", false)
	if err != nil {
		t.Errorf("ServiceStatus(details=false) returned unexpected err: %v", err)
	}

	// 2. Not running / offline socket with details=true
	err = ServiceStatus(ctx, "/tmp/nonexistent_test.sock", true)
	if err != nil {
		t.Errorf("ServiceStatus(details=true) returned unexpected err: %v", err)
	}
}

func TestSocketOwnerSummary(t *testing.T) {
	// Empty socket path
	if got := SocketOwnerSummary(""); got != "" {
		t.Errorf("SocketOwnerSummary(\"\") = %q, want empty", got)
	}

	// Non-existent socket path
	if got := SocketOwnerSummary("/tmp/nonexistent_test_owner.sock"); got != "" {
		t.Errorf("SocketOwnerSummary(nonexistent) = %q, want empty", got)
	}

	// Existing file
	tmpFile := filepath.Join(t.TempDir(), "dummy.sock")
	_ = os.WriteFile(tmpFile, []byte(""), 0644)
	_ = SocketOwnerSummary(tmpFile)
}

func TestServiceManager_InstallHint_DomainCandidates_LoadServiceEnv(t *testing.T) {
	mgr := ServiceManager{
		Kind: "darwin",
	}
	if hint := mgr.InstallHint(); !strings.Contains(hint, "agentusage") {
		t.Errorf("InstallHint() = %q", hint)
	}
	if doms := mgr.domainCandidates(); len(doms) == 0 {
		t.Error("domainCandidates() should return candidates on darwin")
	}

	// LoadServiceEnv should parse daemon.env file if present
	stateDir, err := config.DefaultStateDir()
	if err == nil && stateDir != "" {
		_ = os.MkdirAll(stateDir, 0755)
		envPath := filepath.Join(stateDir, "daemon.env")
		_ = os.WriteFile(envPath, []byte("# comment line\n\nTEST_AGENTUSAGE_ENV_TEST_VAR=\"test_val_123\"\nINVALID_LINE\n"), 0644)
		defer os.Remove(envPath)
		LoadServiceEnv()
		if os.Getenv("TEST_AGENTUSAGE_ENV_TEST_VAR") != "test_val_123" {
			t.Errorf("TEST_AGENTUSAGE_ENV_TEST_VAR = %q, want test_val_123", os.Getenv("TEST_AGENTUSAGE_ENV_TEST_VAR"))
		}
	}
}

func TestInstallService_And_RunCommand(t *testing.T) {
	// 1. RunCommand success
	out, err := RunCommand("echo", "agentusage-test")
	if err != nil || out != "agentusage-test" {
		t.Errorf("RunCommand(echo) = %q, err=%v", out, err)
	}

	// 2. RunCommand failure
	_, err = RunCommand("sh", "-c", "echo 'cmd error' >&2; exit 1")
	if err == nil {
		t.Error("expected error from failed command")
	}

	// 3. InstallService from test binary (which is transient) should return transient error
	err = InstallService("/tmp/test.sock")
	if err == nil {
		t.Error("expected error installing service from transient test binary")
	}
}

func TestLaunchdPlist_UsesDaemonRunSubcommand(t *testing.T) {
	plist := launchdPlist(
		"/tmp/agentusage",
		"/tmp/agentusage.sock",
		"/tmp/agentusage.stdout.log",
		"/tmp/agentusage.stderr.log",
		map[string]string{"OPENAI_API_KEY": "sk-test"},
	)

	if !strings.Contains(plist, "<string>daemon</string>\n\t\t<string>run</string>") {
		t.Fatalf("launchd plist does not include daemon run subcommand:\n%s", plist)
	}
	if !strings.Contains(plist, "<key>EnvironmentVariables</key>") || !strings.Contains(plist, "<key>OPENAI_API_KEY</key>") {
		t.Fatalf("launchd plist does not include env vars:\n%s", plist)
	}
}

func TestIsLaunchctlAlreadyRunning(t *testing.T) {
	if !isLaunchctlAlreadyRunning(assertErr("launchctl kickstart failed: service already running")) {
		t.Fatal("expected service already running error to be detected")
	}
	if !isLaunchctlAlreadyRunning(assertErr("launchctl kickstart failed: already running")) {
		t.Fatal("expected already running error to be detected")
	}
	if isLaunchctlAlreadyRunning(assertErr("launchctl kickstart failed: no such process")) {
		t.Fatal("did not expect no such process error to be treated as already running")
	}
}

func assertErr(msg string) error {
	return &testErr{msg: msg}
}

type testErr struct {
	msg string
}

func (e *testErr) Error() string {
	return e.msg
}

func TestSystemdUnit_UsesDaemonRunSubcommand(t *testing.T) {
	unit := systemdUnit("/usr/local/bin/agentusage", "/tmp/agentusage.sock", "/tmp/agentusage.env")

	if !strings.Contains(unit, "ExecStart=/usr/local/bin/agentusage daemon run --socket-path /tmp/agentusage.sock") {
		t.Fatalf("systemd unit does not include daemon run subcommand:\n%s", unit)
	}
	if !strings.Contains(unit, "EnvironmentFile=-/tmp/agentusage.env") {
		t.Fatalf("systemd unit does not include env file:\n%s", unit)
	}
	if !strings.Contains(unit, "Environment=PATH=%h/.local/bin:%h/bin:") {
		t.Fatalf("systemd unit does not prepend user-local bin to PATH:\n%s", unit)
	}
}

func TestServiceManager_Install_RejectsTransientExe(t *testing.T) {
	mgr := ServiceManager{
		Kind:    "linux",
		exePath: "/tmp/go-build12345/exe/agentusage",
	}

	err := mgr.Install()
	if err == nil {
		t.Fatal("expected error when installing service from transient executable")
	}
	if !strings.Contains(err.Error(), "refusing to install telemetry daemon service from transient executable") {
		t.Errorf("error = %q, want transient executable refusal message", err)
	}
}

func TestServiceManager_Install_InvalidUnitDir(t *testing.T) {
	// A regular file used as a directory makes MkdirAll fail on every OS
	// (on Windows /dev/null/... is an ordinary, creatable path).
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	mgr := ServiceManager{
		Kind:     "linux",
		exePath:  "/usr/local/bin/agentusage",
		unitPath: filepath.Join(blocker, "agentusage.service"),
		stateDir: filepath.Join(blocker, "state"),
	}

	err := mgr.installSystemdUser()
	if err == nil {
		t.Error("expected error when creating unit in invalid dir")
	}
}

func TestCurrentServiceEnvSnapshot_IncludesKnownConfiguredVars(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-openai")
	t.Setenv("ZEN_API_KEY", "sk-zen")
	t.Setenv("AGENTUSAGE_HUB_TOKEN", "hub-secret")
	t.Setenv("UNRELATED_ENV", "ignore-me")

	env := currentServiceEnvSnapshot()

	if env["OPENAI_API_KEY"] != "sk-openai" {
		t.Fatalf("OPENAI_API_KEY = %q, want sk-openai", env["OPENAI_API_KEY"])
	}
	if env["ZEN_API_KEY"] != "sk-zen" {
		t.Fatalf("ZEN_API_KEY = %q, want sk-zen", env["ZEN_API_KEY"])
	}
	if env["AGENTUSAGE_HUB_TOKEN"] != "hub-secret" {
		t.Fatalf("AGENTUSAGE_HUB_TOKEN = %q, want hub-secret", env["AGENTUSAGE_HUB_TOKEN"])
	}
	if _, ok := env["UNRELATED_ENV"]; ok {
		t.Fatal("unexpected unrelated env var in snapshot")
	}
}

func TestWriteServiceEnvFile_WritesQuotedSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.env")
	err := writeServiceEnvFile(path, map[string]string{
		"OPENAI_API_KEY": "sk-openai",
		"OLLAMA_HOST":    "http://127.0.0.1:11434",
	})
	if err != nil {
		t.Fatalf("writeServiceEnvFile error: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile error: %v", err)
	}
	text := string(data)
	if !strings.Contains(text, `OPENAI_API_KEY="sk-openai"`) {
		t.Fatalf("env file missing quoted OPENAI_API_KEY:\n%s", text)
	}
	if !strings.Contains(text, `OLLAMA_HOST="http://127.0.0.1:11434"`) {
		t.Fatalf("env file missing quoted OLLAMA_HOST:\n%s", text)
	}
}

func TestTaskXML_RoundTripsExecAndArgs(t *testing.T) {
	m := ServiceManager{Kind: "windows", exePath: `C:\a&b <x>\agentusage.exe`, socketPath: `C:\s "q"\telemetry.sock`}
	doc, err := m.taskXML()
	if err != nil {
		t.Fatal(err)
	}
	var task struct {
		Exec struct {
			Command   string `xml:"Command"`
			Arguments string `xml:"Arguments"`
		} `xml:"Actions>Exec"`
	}
	body := doc[strings.Index(doc, "?>")+2:] // drop the UTF-16 declaration for the UTF-8 decoder
	if err := xml.Unmarshal([]byte(body), &task); err != nil {
		t.Fatalf("task XML does not parse: %v\n%s", err, doc)
	}
	if task.Exec.Command != m.exePath {
		t.Errorf("Command = %q, want %q", task.Exec.Command, m.exePath)
	}
	if want := `daemon run --socket-path "` + m.socketPath + `"`; task.Exec.Arguments != want {
		t.Errorf("Arguments = %q, want %q", task.Exec.Arguments, want)
	}
}
