package daemon

import (
	"context"
	"encoding/xml"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/nurulislamz/agentusage/internal/config"
)

const (
	LaunchdDaemonLabel = "com.agentusage.telemetryd"
	SystemdDaemonUnit  = "agentusage-telemetry.service"
	// WindowsScheduledTask is the Task Scheduler task name used on Windows. A
	// logon-triggered scheduled task running in the user session is the analogue
	// of the launchd LaunchAgent / systemd --user unit on macOS / Linux.
	WindowsScheduledTask = "agentUsage Telemetry Daemon"
)

type ServiceManager struct {
	Kind       string
	exePath    string
	socketPath string
	stateDir   string
	unitPath   string
}

func (m ServiceManager) StdoutLogPath() string {
	if strings.TrimSpace(m.stateDir) == "" {
		return ""
	}
	return filepath.Join(m.stateDir, "daemon.stdout.log")
}

func (m ServiceManager) StderrLogPath() string {
	if strings.TrimSpace(m.stateDir) == "" {
		return ""
	}
	return filepath.Join(m.stateDir, "daemon.stderr.log")
}

func (m ServiceManager) EnvFilePath() string {
	if strings.TrimSpace(m.stateDir) == "" {
		return ""
	}
	return filepath.Join(m.stateDir, "daemon.env")
}

func (m ServiceManager) StatusHint() string {
	switch m.Kind {
	case "darwin":
		return "launchctl print gui/$(id -u)/" + LaunchdDaemonLabel
	case "linux":
		return "systemctl --user status " + SystemdDaemonUnit
	case "windows":
		return `schtasks /Query /TN "` + WindowsScheduledTask + `" /V /FO LIST`
	default:
		return ""
	}
}

// LoadServiceEnv loads KEY="value" pairs from the daemon env file written at
// install time (see writeServiceEnvFile) into the process environment, setting
// only variables that are not already present. On macOS/Linux the launchd/
// systemd unit injects this file directly; on Windows a scheduled task cannot,
// so the daemon loads it itself. Calling it on every platform is safe because it
// never overwrites an already-set variable. Missing/unreadable file is a no-op.
func LoadServiceEnv() {
	stateDir, err := config.DefaultStateDir()
	if err != nil || strings.TrimSpace(stateDir) == "" {
		return
	}
	data, err := os.ReadFile(filepath.Join(stateDir, "daemon.env"))
	if err != nil {
		return
	}
	for _, raw := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, quoted, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if _, present := os.LookupEnv(key); present {
			continue
		}
		value := strings.TrimSpace(quoted)
		if unquoted, err := strconv.Unquote(value); err == nil {
			value = unquoted
		}
		_ = os.Setenv(key, value)
	}
}

func NewServiceManager(socketPath string) (ServiceManager, error) {
	exePath, err := os.Executable()
	if err != nil {
		return ServiceManager{}, fmt.Errorf("resolve executable path: %w", err)
	}
	return NewServiceManagerWithExecutable(socketPath, exePath)
}

func NewServiceManagerWithExecutable(socketPath, exePath string) (ServiceManager, error) {
	stateDir, err := config.DefaultStateDir()
	if err != nil {
		return ServiceManager{}, err
	}

	manager := ServiceManager{
		Kind:       runtime.GOOS,
		exePath:    strings.TrimSpace(exePath),
		socketPath: strings.TrimSpace(socketPath),
		stateDir:   stateDir,
	}

	switch runtime.GOOS {
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil {
			return ServiceManager{}, fmt.Errorf("resolve home dir: %w", err)
		}
		manager.unitPath = filepath.Join(home, "Library", "LaunchAgents", LaunchdDaemonLabel+".plist")
	case "linux":
		home, err := os.UserHomeDir()
		if err != nil {
			return ServiceManager{}, fmt.Errorf("resolve home dir: %w", err)
		}
		manager.unitPath = filepath.Join(home, ".config", "systemd", "user", SystemdDaemonUnit)
	case "windows":
		// The scheduled task isn't a file; we write the generated task XML here
		// at install time so IsInstalled()/diagnostics have a stable marker.
		manager.unitPath = filepath.Join(stateDir, "daemon.task.xml")
	default:
		manager.Kind = "unsupported"
	}
	return manager, nil
}

func (m ServiceManager) IsSupported() bool {
	return m.Kind == "darwin" || m.Kind == "linux" || m.Kind == "windows"
}

func (m ServiceManager) IsInstalled() bool {
	if strings.TrimSpace(m.unitPath) == "" {
		return false
	}
	_, err := os.Stat(m.unitPath)
	return err == nil
}

func (m ServiceManager) InstallHint() string {
	return "agentusage daemon install"
}

func (m ServiceManager) domainCandidates() []string {
	uid := fmt.Sprintf("%d", os.Getuid())
	return []string{"gui/" + uid, "user/" + uid}
}

func RunCommand(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	output, err := cmd.CombinedOutput()
	trimmed := strings.TrimSpace(string(output))
	if err != nil {
		if trimmed != "" {
			return trimmed, fmt.Errorf("%s %s failed: %w (%s)", name, strings.Join(args, " "), err, trimmed)
		}
		return trimmed, fmt.Errorf("%s %s failed: %w", name, strings.Join(args, " "), err)
	}
	return trimmed, nil
}

func InstallService(socketPath string) error {
	manager, err := NewServiceManager(socketPath)
	if err != nil {
		return err
	}
	if !manager.IsSupported() {
		return fmt.Errorf("daemon service install is unsupported on %s", runtime.GOOS)
	}
	return manager.Install()
}

func UninstallService(socketPath string) error {
	manager, err := NewServiceManager(socketPath)
	if err != nil {
		return err
	}
	if !manager.IsSupported() {
		return fmt.Errorf("daemon service uninstall is unsupported on %s", runtime.GOOS)
	}
	return manager.Uninstall()
}

func ServiceStatus(ctx context.Context, socketPath string, details bool) error {
	socketPath = strings.TrimSpace(socketPath)
	manager, err := NewServiceManager(socketPath)
	if err != nil {
		return err
	}

	supported := manager.IsSupported()
	installed := manager.IsInstalled()
	exePath := strings.TrimSpace(manager.exePath)
	exeExists := false
	if _, statErr := os.Stat(exePath); statErr == nil {
		exeExists = true
	}

	client := NewClient(socketPath)
	healthCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	health, healthErr := client.HealthInfo(healthCtx)

	fmt.Println("Telemetry Daemon Status")
	fmt.Printf("  Manager: %s (supported: %s)\n", manager.Kind, yesNo(supported))
	fmt.Printf("  Installed: %s\n", yesNo(installed))
	fmt.Printf("  Running: %s\n", yesNo(healthErr == nil))
	fmt.Printf("  Socket: %s\n", socketPath)
	fmt.Printf("  Unit file: %s\n", valueOrNA(strings.TrimSpace(manager.unitPath)))
	fmt.Printf("  Executable: %s\n", valueOrNA(exePath))
	fmt.Printf("  Executable exists: %s\n", yesNo(exeExists))
	fmt.Printf("  Executable transient: %s\n", yesNo(isTransientExecutablePath(manager.exePath)))

	if healthErr != nil {
		fmt.Printf("  Health error: %v\n", healthErr)
		if owner := SocketOwnerSummary(socketPath); strings.TrimSpace(owner) != "" {
			fmt.Printf("  Socket owner: %s\n", owner)
		}
		lastError := LastErrorLine(manager.StderrLogPath())
		if lastError != "" {
			fmt.Printf("  Last daemon error: %s\n", lastError)
		}
		fmt.Println("")
		fmt.Println("Next steps")
		if !installed {
			fmt.Println("  1. Install the service: ./bin/agentusage daemon install")
		} else {
			fmt.Println("  1. Reinstall to refresh the unit and restart: ./bin/agentusage daemon install")
		}
		fmt.Printf("  2. Check manager state: %s\n", manager.StatusHint())
		if stderrPath := strings.TrimSpace(manager.StderrLogPath()); stderrPath != "" {
			fmt.Printf("  3. Tail daemon logs: tail -n 80 %s\n", stderrPath)
		}
		if details {
			fmt.Println("")
			fmt.Println("Diagnostics")
			fmt.Println(StartupDiagnostics(manager, socketPath))
		} else {
			fmt.Println("")
			fmt.Println("Tip: rerun with --details for full diagnostics.")
		}
	} else {
		fmt.Printf("  Daemon version: %s\n", strings.TrimSpace(health.DaemonVersion))
		fmt.Printf("  API version: %s (compatible: %s)\n", strings.TrimSpace(health.APIVersion), yesNo(HealthAPICompatible(health)))
		fmt.Printf("  Provider registry: %s (compatible: %s)\n", strings.TrimSpace(health.ProviderRegistry), yesNo(HealthProviderRegistryCompatible(health)))
		fmt.Printf("  Overall compatibility: %s\n", yesNo(HealthCurrent(health)))
		if details {
			fmt.Println("")
			fmt.Println("Diagnostics")
			fmt.Println(StartupDiagnostics(manager, socketPath))
		}
	}
	return nil
}

func LastErrorLine(path string) string {
	tail := TailFile(strings.TrimSpace(path), 120)
	if strings.TrimSpace(tail) == "" {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(tail, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "Error: ") {
			return strings.TrimPrefix(line, "Error: ")
		}
	}
	return ""
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

var daemonInstallEnvVars = []string{
	"OPENAI_API_KEY",
	"ANTHROPIC_API_KEY",
	"OPENROUTER_API_KEY",
	"GROQ_API_KEY",
	"MISTRAL_API_KEY",
	"DEEPSEEK_API_KEY",
	"MOONSHOT_API_KEY",
	"XAI_API_KEY",
	"ZAI_API_KEY",
	"ZHIPUAI_API_KEY",
	"ZEN_API_KEY",
	"OPENCODE_API_KEY",
	"GEMINI_API_KEY",
	"GOOGLE_API_KEY",
	"OLLAMA_API_KEY",
	"OLLAMA_HOST",
	"ALIBABA_CLOUD_API_KEY",
	"AGENTUSAGE_DEBUG",
	// Hub exporter Bearer token. Captured at install time so the daemon's
	// exporter can authenticate to a remote hub without the operator having
	// to hand-edit the platform service file.
	"AGENTUSAGE_HUB_TOKEN",
}

func currentServiceEnvSnapshot() map[string]string {
	env := make(map[string]string)
	for _, key := range daemonInstallEnvVars {
		if value, ok := os.LookupEnv(key); ok && strings.TrimSpace(value) != "" {
			env[key] = value
		}
	}
	return env
}

func writeServiceEnvFile(path string, env map[string]string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create service env dir: %w", err)
	}

	keys := slices.Sorted(maps.Keys(env))

	var b strings.Builder
	b.WriteString("# Generated by `agentusage daemon install`.\n")
	b.WriteString("# Re-run install after changing API key environment variables.\n")
	for _, key := range keys {
		b.WriteString(key)
		b.WriteString("=")
		b.WriteString(strconv.Quote(env[key]))
		b.WriteString("\n")
	}

	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		return fmt.Errorf("write service env file: %w", err)
	}
	return nil
}

func valueOrNA(v string) string {
	if strings.TrimSpace(v) == "" {
		return "n/a"
	}
	return v
}

func SocketOwnerSummary(socketPath string) string {
	socketPath = strings.TrimSpace(socketPath)
	if socketPath == "" {
		return ""
	}
	if _, err := os.Stat(socketPath); err != nil {
		return ""
	}
	out, err := RunCommand("lsof", "-n", "-Fpcn", socketPath)
	if err == nil {
		if summary := parseLSOFFirstRecord(out); summary != "" {
			return summary
		}
	}

	out, err = RunCommand("lsof", "-n", socketPath)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(TailTextLines(out, 2))
}

func isTransientExecutablePath(path string) bool {
	p := strings.TrimSpace(path)
	if p == "" {
		return true
	}
	normalized := filepath.ToSlash(strings.ToLower(filepath.Clean(p)))
	if strings.Contains(normalized, "/go-build") || strings.Contains(normalized, "/.cache/go-build") {
		return true
	}
	tmpRoot := filepath.ToSlash(strings.ToLower(filepath.Clean(os.TempDir())))
	if tmpRoot != "" && tmpRoot != "." && strings.HasPrefix(normalized, tmpRoot) {
		return true
	}
	return false
}

func parseLSOFFirstRecord(out string) string {
	var (
		pid  string
		cmd  string
		name string
	)
	for _, rawLine := range strings.Split(out, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		switch line[0] {
		case 'p':
			if pid == "" {
				pid = strings.TrimSpace(line[1:])
			}
		case 'c':
			if cmd == "" {
				cmd = strings.TrimSpace(line[1:])
			}
		case 'n':
			if name == "" {
				name = strings.TrimSpace(line[1:])
			}
		}
		if pid != "" && cmd != "" && name != "" {
			break
		}
	}
	var parts []string
	if pid != "" {
		parts = append(parts, "pid="+pid)
	}
	if cmd != "" {
		parts = append(parts, "command="+cmd)
	}
	if name != "" {
		parts = append(parts, "socket="+name)
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

// ResolveStableExecutable attempts to find a non-transient binary path if the current
// executable is running from a build cache or temporary directory.
func ResolveStableExecutable(currentExe string) string {
	if !isTransientExecutablePath(currentExe) {
		return currentExe
	}

	binName := "agentusage"
	if runtime.GOOS == "windows" {
		binName = "agentusage.exe"
	}

	// 1. Check relative to current working directory
	candidates := []string{
		filepath.Join("bin", binName),
		filepath.Join("..", "bin", binName),
	}

	// 2. Check ~/.local/bin/agentusage
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, filepath.Join(home, ".local", "bin", binName))
	}

	for _, cand := range candidates {
		abs, err := filepath.Abs(cand)
		if err == nil {
			if fi, err := os.Stat(abs); err == nil && !fi.IsDir() && !isTransientExecutablePath(abs) {
				return abs
			}
		}
	}

	// 3. Check system PATH
	if p, err := exec.LookPath(binName); err == nil {
		if abs, err := filepath.Abs(p); err == nil && !isTransientExecutablePath(abs) {
			return abs
		}
	}

	return currentExe
}

// Install registers and starts the daemon as a per-user service that starts
// at login: a launchd LaunchAgent on macOS, a systemd --user unit on Linux,
// and on Windows a logon-triggered Scheduled Task in the user context (no
// Administrator, Service Control Manager or session-0 isolation needed).
func (m ServiceManager) Install() error {
	if !m.IsSupported() {
		return fmt.Errorf("daemon service install is unsupported on %s", runtime.GOOS)
	}
	if isTransientExecutablePath(m.exePath) {
		bin := "./bin/agentusage"
		if m.Kind == "windows" {
			bin = "agentusage"
		}
		return fmt.Errorf(
			"refusing to install telemetry daemon service from transient executable %q (likely from `go run`); build a stable binary first, then run `%s daemon install`",
			m.exePath, bin,
		)
	}
	switch m.Kind {
	case "darwin":
		return m.installLaunchd()
	case "linux":
		return m.installSystemdUser()
	default:
		return m.installScheduledTask()
	}
}

func (m ServiceManager) Uninstall() error {
	switch m.Kind {
	case "darwin":
		return m.uninstallLaunchd()
	case "linux":
		return m.uninstallSystemdUser()
	case "windows":
		return m.uninstallScheduledTask()
	}
	return fmt.Errorf("daemon service uninstall is unsupported on %s", runtime.GOOS)
}

func (m ServiceManager) Start() error {
	var err error
	switch m.Kind {
	case "darwin":
		return m.startLaunchd()
	case "linux":
		_, err = RunCommand("systemctl", "--user", "start", SystemdDaemonUnit)
	case "windows":
		_, err = RunCommand("schtasks", "/Run", "/TN", WindowsScheduledTask)
	default:
		err = fmt.Errorf("daemon service start is unsupported on %s", runtime.GOOS)
	}
	return err
}

func (m ServiceManager) installLaunchd() error {
	if err := os.MkdirAll(filepath.Dir(m.unitPath), 0o755); err != nil {
		return fmt.Errorf("create launch agents dir: %w", err)
	}
	if err := os.MkdirAll(m.stateDir, 0o755); err != nil {
		return fmt.Errorf("create telemetry state dir: %w", err)
	}

	stdoutPath := filepath.Join(m.stateDir, "daemon.stdout.log")
	stderrPath := filepath.Join(m.stateDir, "daemon.stderr.log")
	env := currentServiceEnvSnapshot()
	if err := writeServiceEnvFile(m.EnvFilePath(), env); err != nil {
		return err
	}
	content := launchdPlist(m.exePath, m.socketPath, stdoutPath, stderrPath, env)
	if err := os.WriteFile(m.unitPath, []byte(content), 0o644); err != nil {
		return fmt.Errorf("write launchd plist: %w", err)
	}

	var lastErr error
	for _, domain := range m.domainCandidates() {
		_, _ = RunCommand("launchctl", "bootout", domain+"/"+LaunchdDaemonLabel)
		if _, err := RunCommand("launchctl", "bootstrap", domain, m.unitPath); err != nil {
			lastErr = err
			continue
		}
		if _, err := RunCommand("launchctl", "kickstart", domain+"/"+LaunchdDaemonLabel); err != nil && !isLaunchctlAlreadyRunning(err) {
			lastErr = err
			continue
		}
		return nil
	}
	if lastErr != nil {
		return lastErr
	}
	return fmt.Errorf("launchd bootstrap failed")
}

func (m ServiceManager) uninstallLaunchd() error {
	var lastErr error
	for _, domain := range m.domainCandidates() {
		_, err := RunCommand("launchctl", "bootout", domain+"/"+LaunchdDaemonLabel)
		if err != nil {
			if isLaunchctlNoSuchProcess(err) {
				continue
			}
			lastErr = err
		}
	}
	if err := os.Remove(m.unitPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove launchd plist: %w", err)
	}
	if lastErr != nil {
		return lastErr
	}
	return nil
}

func isLaunchctlNoSuchProcess(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	return strings.Contains(msg, "no such process") || strings.Contains(msg, "boot-out failed: 3")
}

func isLaunchctlAlreadyRunning(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	return strings.Contains(msg, "already running") || strings.Contains(msg, "service already running")
}

func (m ServiceManager) startLaunchd() error {
	var lastErr error
	for _, domain := range m.domainCandidates() {
		if _, err := RunCommand("launchctl", "kickstart", domain+"/"+LaunchdDaemonLabel); err == nil || isLaunchctlAlreadyRunning(err) {
			return nil
		} else {
			lastErr = err
		}
	}
	if !m.IsInstalled() {
		return fmt.Errorf("launchd service is not installed")
	}
	var bootstrapErr error
	for _, domain := range m.domainCandidates() {
		if _, err := RunCommand("launchctl", "bootstrap", domain, m.unitPath); err != nil {
			bootstrapErr = err
			continue
		}
		if _, err := RunCommand("launchctl", "kickstart", domain+"/"+LaunchdDaemonLabel); err == nil || isLaunchctlAlreadyRunning(err) {
			return nil
		} else {
			bootstrapErr = err
		}
	}
	if bootstrapErr != nil {
		return bootstrapErr
	}
	return lastErr
}

func launchdPlist(exePath, socketPath, stdoutPath, stderrPath string, env map[string]string) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>
		<string>%s</string>
		<string>daemon</string>
		<string>run</string>
		<string>--socket-path</string>
		<string>%s</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>Crashed</key>
		<true/>
	</dict>
	<key>ThrottleInterval</key>
	<integer>30</integer>
	<key>StandardOutPath</key>
	<string>%s</string>
	<key>StandardErrorPath</key>
	<string>%s</string>
`, LaunchdDaemonLabel, xmlEscape(exePath), xmlEscape(socketPath), xmlEscape(stdoutPath), xmlEscape(stderrPath)))

	if len(env) > 0 {
		keys := slices.Sorted(maps.Keys(env))
		b.WriteString("\t<key>EnvironmentVariables</key>\n")
		b.WriteString("\t<dict>\n")
		for _, key := range keys {
			b.WriteString("\t\t<key>")
			b.WriteString(xmlEscape(key))
			b.WriteString("</key>\n")
			b.WriteString("\t\t<string>")
			b.WriteString(xmlEscape(env[key]))
			b.WriteString("</string>\n")
		}
		b.WriteString("\t</dict>\n")
	}

	b.WriteString("</dict>\n</plist>\n")
	return b.String()
}

func xmlEscape(in string) string {
	var b strings.Builder
	if err := xml.EscapeText(&b, []byte(in)); err != nil {
		return in
	}
	return b.String()
}

func (m ServiceManager) installSystemdUser() error {
	if err := os.MkdirAll(filepath.Dir(m.unitPath), 0o755); err != nil {
		return fmt.Errorf("create systemd user dir: %w", err)
	}
	if err := os.MkdirAll(m.stateDir, 0o755); err != nil {
		return fmt.Errorf("create telemetry state dir: %w", err)
	}
	if err := writeServiceEnvFile(m.EnvFilePath(), currentServiceEnvSnapshot()); err != nil {
		return err
	}

	content := systemdUnit(m.exePath, m.socketPath, m.EnvFilePath())
	if err := os.WriteFile(m.unitPath, []byte(content), 0o644); err != nil {
		return fmt.Errorf("write systemd unit: %w", err)
	}
	if _, err := RunCommand("systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}
	if _, err := RunCommand("systemctl", "--user", "enable", SystemdDaemonUnit); err != nil {
		return err
	}
	// enable --now does not restart an already-running unit, so a second
	// `make install` would leave the old binary in memory.
	if _, err := RunCommand("systemctl", "--user", "restart", SystemdDaemonUnit); err != nil {
		return err
	}
	return nil
}

func (m ServiceManager) uninstallSystemdUser() error {
	_, _ = RunCommand("systemctl", "--user", "disable", "--now", SystemdDaemonUnit)
	if err := os.Remove(m.unitPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove systemd unit: %w", err)
	}
	_, _ = RunCommand("systemctl", "--user", "daemon-reload")
	return nil
}

func systemdUnit(exePath, socketPath, envFilePath string) string {
	return fmt.Sprintf(`[Unit]
Description=agentUsage Telemetry Daemon
After=default.target

[Service]
Type=simple
Environment=PATH=%%h/.local/bin:%%h/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
EnvironmentFile=-%s
ExecStart=%s daemon run --socket-path %s
Restart=always
RestartSec=2
WorkingDirectory=%%h

[Install]
WantedBy=default.target
`, envFilePath, exePath, socketPath)
}

func (m ServiceManager) installScheduledTask() error {
	if err := os.MkdirAll(m.stateDir, 0o755); err != nil {
		return fmt.Errorf("create telemetry state dir: %w", err)
	}
	// Capture API keys / settings so the daemon (which a scheduled task can't
	// inject env into) can load them via LoadServiceEnv at startup.
	if err := writeServiceEnvFile(m.EnvFilePath(), currentServiceEnvSnapshot()); err != nil {
		return err
	}
	xml, err := m.taskXML()
	if err != nil {
		return err
	}
	// schtasks /Create /XML requires the definition file to be UTF-16.
	if err := os.WriteFile(m.unitPath, utf16LEBytes(xml), 0o644); err != nil {
		return fmt.Errorf("write scheduled task definition: %w", err)
	}
	if _, err := RunCommand("schtasks", "/Create", "/TN", WindowsScheduledTask, "/XML", m.unitPath, "/F"); err != nil {
		// Keep IsInstalled() honest: drop the marker if registration failed.
		_ = os.Remove(m.unitPath)
		return err
	}
	// Start immediately, matching systemd `enable --now` / launchd RunAtLoad so
	// `daemon install` leaves the daemon running, not just registered for next
	// logon.
	return m.Start()
}

func (m ServiceManager) uninstallScheduledTask() error {
	// Stop the running instance first (parity with systemd `disable --now` /
	// launchd bootout), then delete the task. Both are best-effort/idempotent.
	_, _ = RunCommand("schtasks", "/End", "/TN", WindowsScheduledTask)
	_, _ = RunCommand("schtasks", "/Delete", "/TN", WindowsScheduledTask, "/F")
	if err := os.Remove(m.unitPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove scheduled task definition: %w", err)
	}
	return nil
}

// taskXML builds a Task Scheduler 1.2 definition: a logon trigger for the
// current user, least-privilege interactive token (no stored password), restart
// on failure, and a cmd.exe action that runs the daemon with stdout/stderr
// redirected to the same log files macOS/Linux use, so StartupDiagnostics can
// tail them identically.
func (m ServiceManager) taskXML() (string, error) {
	u, err := user.Current()
	if err != nil {
		return "", fmt.Errorf("resolve current user: %w", err)
	}
	userID := xmlEscape(u.Username)
	// Run the binary directly (not via cmd.exe). schtasks /End terminates the
	// task's own process, so a wrapper shell would be killed while orphaning the
	// daemon child — running agentusage directly lets uninstall actually stop it.
	args := fmt.Sprintf(`daemon run --socket-path "%s"`, m.socketPath)
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>agentUsage Telemetry Daemon</Description>
  </RegistrationInfo>
  <Triggers>
    <LogonTrigger>
      <Enabled>true</Enabled>
      <UserId>%s</UserId>
    </LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <UserId>%s</UserId>
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>false</Hidden>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <RestartOnFailure>
      <Interval>PT1M</Interval>
      <Count>999</Count>
    </RestartOnFailure>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>%s</Command>
      <Arguments>%s</Arguments>
    </Exec>
  </Actions>
</Task>`, userID, userID, xmlEscape(m.exePath), xmlEscape(args)), nil
}

// utf16LEBytes encodes s as little-endian UTF-16 with a BOM, the encoding
// `schtasks /Create /XML` requires for its task-definition file.
func utf16LEBytes(s string) []byte {
	codes := utf16.Encode([]rune(s))
	out := make([]byte, 0, len(codes)*2+2)
	out = append(out, 0xFF, 0xFE) // UTF-16 LE BOM
	for _, c := range codes {
		out = append(out, byte(c), byte(c>>8))
	}
	return out
}
