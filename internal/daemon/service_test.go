package daemon

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// testManager is a manager whose commands are recorded, not run.
func testManager(t *testing.T) (ServiceManager, *[]string) {
	t.Helper()
	dir := t.TempDir()
	commands := &[]string{}
	swap(t, &runCommand, func(name string, args ...string) (string, error) {
		command := strings.Join(append([]string{name}, args...), " ")
		*commands = append(*commands, command)
		return "", nil
	})
	return ServiceManager{
		exePath: "/usr/local/bin/agentusage", socketPath: "/tmp/agentusage.sock",
		stateDir: filepath.Join(dir, "state"), unitPath: filepath.Join(dir, "units", "unit"),
	}, commands
}

func TestServiceManager_InstallAndUninstall(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", `sk-"quoted"`)
	m, commands := testManager(t)
	if err := m.Install(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"systemctl --user daemon-reload", "systemctl --user enable " + SystemdDaemonUnit, "systemctl --user restart " + SystemdDaemonUnit}; !reflect.DeepEqual(*commands, want) {
		t.Errorf("commands = %q, want %q", *commands, want)
	}
	unit, _ := os.ReadFile(m.unitPath)
	for _, text := range []string{
		"ExecStart=/usr/local/bin/agentusage daemon run --socket-path /tmp/agentusage.sock\n",
		"EnvironmentFile=-" + m.envFilePath(), "Environment=PATH=%h/.local/bin:%h/bin:",
	} {
		if !strings.Contains(string(unit), text) {
			t.Errorf("unit lacks %q:\n%s", text, unit)
		}
	}
	if strings.Contains(string(unit), "sk-") {
		t.Error("the unit file is world-readable and must not hold API keys")
	}
	if env, err := os.ReadFile(m.envFilePath()); err != nil || !strings.Contains(string(env), `OPENROUTER_API_KEY="sk-\"quoted\""`) {
		t.Errorf("env file = %q, %v", env, err)
	}
	if !m.IsInstalled() {
		t.Error("service should be installed")
	}
	if err := m.Uninstall(); err != nil || m.IsInstalled() {
		t.Errorf("uninstall: %v, installed = %v", err, m.IsInstalled())
	}
}

func TestServiceManager_InstallErrors(t *testing.T) {
	m, _ := testManager(t)
	m.exePath = "/tmp/go-build12345/exe/agentusage"
	if err := m.Install(); err == nil || !strings.Contains(err.Error(), "transient executable") {
		t.Errorf("transient executable: %v", err)
	}
	m, commands := testManager(t)
	if err := os.WriteFile(filepath.Dir(m.unitPath), nil, 0o600); err != nil { // a file where the directory goes
		t.Fatal(err)
	}
	if m.Install() == nil || len(*commands) != 0 {
		t.Error("expected an error before any command runs")
	}
}

func TestLoadServiceEnv(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("COMMAND_CODE_API_KEY", `a "b" \c`)
	t.Setenv("UNRELATED_ENV", "ignore-me")
	m, err := NewServiceManager("")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(m.stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeServiceEnvFile(m.envFilePath()); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(m.envFilePath()); strings.Contains(string(data), "UNRELATED_ENV") {
		t.Errorf("env file has unrelated variables:\n%s", data)
	}
	LoadServiceEnv() // must be quiet about variables that are set
	os.Unsetenv("COMMAND_CODE_API_KEY")
	LoadServiceEnv()
	if got := os.Getenv("COMMAND_CODE_API_KEY"); got != `a "b" \c` {
		t.Errorf("COMMAND_CODE_API_KEY = %q", got)
	}
}

func TestServiceStatus(t *testing.T) {
	for _, details := range []bool{false, true} {
		if err := ServiceStatus(context.Background(), filepath.Join(t.TempDir(), "none.sock"), details); err != nil {
			t.Errorf("ServiceStatus(details=%v) = %v", details, err)
		}
	}
	m, _ := testManager(t)
	if err := os.MkdirAll(m.stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.logPath("stderr"), []byte("Error: first\nUsage:\nError: second one\ntail\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := lastErrorLine(m.logPath("stderr")); got != "second one" {
		t.Errorf("lastErrorLine = %q", got)
	}
	if got := StartupDiagnostics(m); !strings.Contains(got, "service_installed=false") || !strings.Contains(got, "Error: second one\ntail") {
		t.Errorf("diagnostics = %s", got)
	}
	if got := tailLines("a\nb\nc\n", 2); got != "b\nc" {
		t.Errorf("tailLines = %q", got)
	}
}

func TestParseLSOF(t *testing.T) {
	for out, want := range map[string]string{
		"p4321\nckooky\nn/tmp/a.sock\np5\ncother\n": "pid=4321 command=kooky socket=/tmp/a.sock",
		"p9999\n": "pid=9999",
		"":        "",
	} {
		if got := parseLSOF(out); got != want {
			t.Errorf("parseLSOF(%q) = %q, want %q", out, got, want)
		}
	}
}

func TestStableExecutable(t *testing.T) {
	for path, transient := range map[string]bool{
		"": true, "  ": true,
		"/tmp/go-build1234/exe/main":                true,
		"/home/user/.cache/go-build/e9/agentusage":  true,
		filepath.Join(os.TempDir(), "x/agentusage"): true,
		"/usr/local/bin/agentusage":                 false,
	} {
		if got := isTransientExecutablePath(path); got != transient {
			t.Errorf("isTransientExecutablePath(%q) = %v", path, got)
		}
	}
	if got := ResolveStableExecutable("/usr/local/bin/agentusage"); got != "/usr/local/bin/agentusage" {
		t.Errorf("stable path changed to %q", got)
	}
}

func TestRunCommand(t *testing.T) {
	if out, err := RunCommand("go", "version"); err != nil || !strings.HasPrefix(out, "go version") {
		t.Errorf("go version = %q, %v", out, err)
	}
	if _, err := RunCommand("go", "no-such-command"); err == nil {
		t.Error("expected an error from a failing command")
	}
}
