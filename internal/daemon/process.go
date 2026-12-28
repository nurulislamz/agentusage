package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/version"
)

var errOutdated = errors.New("telemetry daemon is out of date")

func classifyError(err error) DaemonState {
	switch {
	case err == nil:
		return DaemonState{Status: DaemonRunning}
	case errors.Is(err, errOutdated):
		return DaemonState{Status: DaemonOutdated, Message: err.Error()}
	}
	return DaemonState{Status: DaemonError, Message: err.Error()}
}

// Replaced by tests, which must never start a real daemon.
var (
	runCommand      = execCommand
	spawnDaemonFunc = spawnDaemonProcess
)

// EnsureRunning returns a client for a healthy, current daemon. When none is
// listening it starts the installed service, or else a background process.
func EnsureRunning(ctx context.Context, socketPath string, verbose bool) (*Client, error) {
	socketPath = strings.TrimSpace(socketPath)
	if socketPath == "" {
		return nil, errors.New("daemon socket path is empty")
	}
	client := NewClient(socketPath)
	health, err := waitForHealth(ctx, client, 1200*time.Millisecond)
	if err != nil {
		manager, managerErr := NewServiceManager(socketPath)
		managed := managerErr == nil && manager.IsInstalled()
		var startErr error
		if managed {
			startErr = manager.Start()
		} else if startErr = spawnDaemonFunc(socketPath, verbose); startErr != nil {
			return nil, fmt.Errorf("start telemetry daemon: %w", startErr)
		}
		// A service manager may report an error and still bring the daemon up.
		if health, err = waitForHealth(ctx, client, 25*time.Second); err != nil {
			if startErr != nil {
				err = fmt.Errorf("start telemetry daemon service: %w", startErr)
			}
			if managed {
				err = fmt.Errorf("%w\n%s", err, startupDiagnostics(manager))
			}
			return nil, err
		}
	}
	if !healthCurrent(health) {
		return nil, fmt.Errorf("%w (running=%s expected=%s); run `agentusage daemon install` to upgrade",
			errOutdated, HealthVersion(health), strings.TrimSpace(version.Version))
	}
	return client, nil
}

func HealthVersion(health HealthResponse) string {
	if v := strings.TrimSpace(health.DaemonVersion); v != "" {
		return v
	}
	return "unknown"
}

// healthCurrent reports whether the running daemon fits this binary. Release
// builds need the same version; dev builds only a compatible one.
func healthCurrent(health HealthResponse) bool {
	return healthAPICompatible(health) && healthRegistryCompatible(health) &&
		(!version.IsRelease(version.Version) || health.DaemonVersion == strings.TrimSpace(version.Version))
}

func healthAPICompatible(health HealthResponse) bool {
	return health.APIVersion == "" || health.APIVersion == APIVersion
}

func healthRegistryCompatible(health HealthResponse) bool {
	return health.ProviderRegistry == providerRegistryHash() ||
		health.ProviderRegistry == "" && !version.IsRelease(version.Version)
}

// waitForHealth retries the health check until it answers or timeout passes.
func waitForHealth(ctx context.Context, client *Client, timeout time.Duration) (HealthResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		tryCtx, tryCancel := context.WithTimeout(ctx, 700*time.Millisecond)
		health, err := client.HealthInfo(tryCtx)
		tryCancel()
		if err == nil {
			return health, nil
		}
		select {
		case <-ctx.Done():
			return HealthResponse{}, fmt.Errorf("telemetry daemon did not become ready at %s: %w", client.SocketPath, err)
		case <-time.After(220 * time.Millisecond):
		}
	}
}

// startupDiagnostics describes the service and its recent logs for bug reports.
func startupDiagnostics(m ServiceManager) string {
	_, exeErr := os.Stat(m.exePath)
	lines := []string{
		fmt.Sprintf("service_installed=%t", m.IsInstalled()),
		"socket_path=" + m.socketPath,
		"unit_path=" + m.unitPath,
		"service_executable=" + m.exePath,
		fmt.Sprintf("service_executable_exists=%t transient=%t", exeErr == nil, core.IsTransientExecutable(m.exePath)),
		"status_cmd=" + statusHint,
	}
	tail := func(label, text string) {
		if text = tailLines(text, 30); text != "" {
			lines = append(lines, label+":\n"+text)
		}
	}
	tail("socket_owner", socketOwnerSummary(m.socketPath))
	for _, path := range []string{m.logPath("stderr"), m.logPath("stdout")} {
		data, _ := os.ReadFile(path)
		tail(path, string(data))
	}
	for _, c := range [][]string{
		{"systemctl", "--user", "status", SystemdDaemonUnit, "--no-pager", "-n", "30"},
		{"journalctl", "--user-unit", SystemdDaemonUnit, "-n", "30", "--no-pager"},
	} {
		out, _ := runCommand(c[0], c[1:]...)
		tail(strings.Join(c, " "), out)
	}
	return strings.Join(lines, "\n")
}

func tailLines(text string, n int) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

func spawnDaemonProcess(socketPath string, verbose bool) error {
	manager, err := NewServiceManager(socketPath)
	if err != nil {
		return err
	}
	args := []string{"daemon", "run", "--socket-path", socketPath}
	if verbose {
		args = append(args, "--verbose")
	}
	cmd := exec.Command(resolveStableExecutable(manager.exePath), args...)
	_ = os.MkdirAll(filepath.Dir(manager.logPath("stdout")), 0o755)
	open := func(name string) *os.File {
		f, _ := os.OpenFile(manager.logPath(name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		return f
	}
	stdout, stderr := open("stdout"), open("stderr")
	defer stdout.Close()
	defer stderr.Close()
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
