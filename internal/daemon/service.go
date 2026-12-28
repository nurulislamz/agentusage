package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/detect"
)

const (
	SystemdDaemonUnit = "agentusage-telemetry.service"
	statusHint        = "systemctl --user status " + SystemdDaemonUnit
)

// ServiceManager installs and starts the daemon as a systemd --user unit.
type ServiceManager struct {
	exePath    string
	socketPath string
	stateDir   string
	unitPath   string
}

func NewServiceManager(socketPath string) (ServiceManager, error) {
	exePath, err := os.Executable()
	if err != nil {
		return ServiceManager{}, fmt.Errorf("resolve executable path: %w", err)
	}
	stateDir, err := config.DefaultStateDir()
	if err != nil {
		return ServiceManager{}, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ServiceManager{}, fmt.Errorf("resolve home dir: %w", err)
	}
	return ServiceManager{
		exePath: exePath, socketPath: strings.TrimSpace(socketPath), stateDir: stateDir,
		unitPath: filepath.Join(home, ".config", "systemd", "user", SystemdDaemonUnit),
	}, nil
}

func (m ServiceManager) logPath(stream string) string {
	return filepath.Join(m.stateDir, "daemon."+stream+".log")
}

func (m ServiceManager) IsInstalled() bool {
	_, err := os.Stat(m.unitPath)
	return err == nil
}

// Install writes the service definition and (re)starts the daemon.
func (m ServiceManager) Install() error {
	if core.IsTransientExecutable(m.exePath) {
		return fmt.Errorf("refusing to install telemetry daemon service from transient executable %q (likely from `go run`); build a stable binary first, then run its `daemon install`", m.exePath)
	}
	for _, dir := range []string{filepath.Dir(m.unitPath), m.stateDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create service dir: %w", err)
		}
	}
	if err := os.WriteFile(m.unitPath, []byte(m.systemdUnit()), 0o644); err != nil {
		return fmt.Errorf("write service definition: %w", err)
	}
	// "enable --now" does not restart a running unit, which would leave the
	// old binary in memory.
	for _, args := range [][]string{{"daemon-reload"}, {"enable", SystemdDaemonUnit}, {"restart", SystemdDaemonUnit}} {
		if _, err := runCommand("systemctl", append([]string{"--user"}, args...)...); err != nil {
			return err
		}
	}
	return nil
}

// Uninstall stops the daemon and removes the service. It is fine if either is
// already gone.
func (m ServiceManager) Uninstall() error {
	_, _ = runCommand("systemctl", "--user", "disable", "--now", SystemdDaemonUnit)
	defer runCommand("systemctl", "--user", "daemon-reload")
	if err := os.Remove(m.unitPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove service definition: %w", err)
	}
	return nil
}

func (m ServiceManager) Start() error {
	_, err := runCommand("systemctl", "--user", "start", SystemdDaemonUnit)
	return err
}

func (m ServiceManager) systemdUnit() string {
	return fmt.Sprintf(`[Unit]
Description=agentUsage Telemetry Daemon
After=default.target

[Service]
Type=simple
Environment=PATH=%%h/.local/bin:%%h/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
ExecStart=%s daemon run --socket-path %s
Restart=always
RestartSec=2
WorkingDirectory=%%h

[Install]
WantedBy=default.target
`, m.exePath, m.socketPath)
}

func execCommand(name string, args ...string) (string, error) {
	output, err := exec.Command(name, args...).CombinedOutput()
	text := strings.TrimSpace(string(output))
	if err != nil {
		return text, fmt.Errorf("%s %s failed: %w (%s)", name, strings.Join(args, " "), err, text)
	}
	return text, nil
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

// ServiceStatus prints the state of the service and the running daemon.
func ServiceStatus(ctx context.Context, socketPath string, details bool) error {
	m, err := NewServiceManager(socketPath)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	health, healthErr := NewClient(m.socketPath).HealthInfo(ctx)
	_, exeErr := os.Stat(m.exePath)

	fmt.Println("Telemetry Daemon Status")
	row := func(label, format string, args ...any) { fmt.Printf("  "+label+": "+format+"\n", args...) }
	row("Installed", "%s", yesNo(m.IsInstalled()))
	row("Running", "%s", yesNo(healthErr == nil))
	row("Socket", "%s", m.socketPath)
	row("Unit file", "%s", m.unitPath)
	row("Executable", "%s", m.exePath)
	row("Executable exists", "%s", yesNo(exeErr == nil))
	row("Executable transient", "%s", yesNo(core.IsTransientExecutable(m.exePath)))
	if healthErr == nil {
		row("Daemon version", "%s", health.DaemonVersion)
		row("API version", "%s (compatible: %s)", health.APIVersion, yesNo(healthAPICompatible(health)))
		row("Provider registry", "%s (compatible: %s)", health.ProviderRegistry, yesNo(healthRegistryCompatible(health)))
		row("Overall compatibility", "%s", yesNo(healthCurrent(health)))
	} else {
		row("Health error", "%v", healthErr)
		if last := lastErrorLine(m.logPath("stderr")); last != "" {
			row("Last daemon error", "%s", last)
		}
		fmt.Println("\nNext steps")
		fmt.Println("  1. Install or refresh the service: agentusage daemon install")
		fmt.Printf("  2. Check service state: %s\n", statusHint)
		fmt.Printf("  3. Read the daemon log: %s\n", m.logPath("stderr"))
		if !details {
			fmt.Println("\nTip: rerun with --details for full diagnostics.")
		}
	}
	if details {
		fmt.Println("\nDiagnostics")
		fmt.Println(startupDiagnostics(m))
	}
	return nil
}

var errorLineRe = regexp.MustCompile(`(?m)^\s*Error: (.*)$`)

// lastErrorLine is the last "Error: …" message in a log file.
func lastErrorLine(path string) string {
	data, _ := os.ReadFile(path)
	if all := errorLineRe.FindAllStringSubmatch(tailLines(string(data), 120), -1); len(all) > 0 {
		return all[len(all)-1][1]
	}
	return ""
}

// socketOwnerSummary names the process holding the socket, if lsof knows.
func socketOwnerSummary(socketPath string) string {
	if _, err := os.Stat(socketPath); err != nil {
		return ""
	}
	out, _ := runCommand("lsof", "-n", "-Fpcn", socketPath)
	return parseLSOF(out)
}

var lsofFieldRe = regexp.MustCompile(`(?m)^([pcn])(.+)$`)

// parseLSOF reads the first process from lsof -F output (one field per line).
func parseLSOF(out string) string {
	names := map[string]string{"p": "pid", "c": "command", "n": "socket"}
	var parts []string
	for _, m := range lsofFieldRe.FindAllStringSubmatch(out, -1) {
		if name := names[m[1]]; name != "" {
			parts = append(parts, name+"="+strings.TrimSpace(m[2]))
			delete(names, m[1])
		}
	}
	return strings.Join(parts, " ")
}

// resolveStableExecutable finds an installed agentusage when the current one
// is a temporary build; otherwise it returns currentExe.
func resolveStableExecutable(currentExe string) string {
	if !core.IsTransientExecutable(currentExe) {
		return currentExe
	}
	for _, candidate := range []string{filepath.Join("bin", "agentusage"), filepath.Join("..", "bin", "agentusage"), detect.FindBinary("agentusage")} {
		path, err := exec.LookPath(candidate)
		if err != nil && !errors.Is(err, exec.ErrDot) {
			continue
		}
		if path, err = filepath.Abs(path); err == nil && !core.IsTransientExecutable(path) {
			return path
		}
	}
	return currentExe
}
