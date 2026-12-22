package webserve

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// DetachConfig starts a background `agentusage serve` child.
type DetachConfig struct {
	Executable string
	Args       []string
	PIDPath    string
	LogPath    string
	HealthURL  string // polled until it answers; empty skips the check
	ExtraEnv   []string
}

func PIDFile(stateDir string) string { return filepath.Join(stateDir, "serve.pid") }
func LogFile(stateDir string) string { return filepath.Join(stateDir, "serve.log") }

// ChildServeArgs turns os.Args into the detached child's arguments: without
// --detach, --stop and --open, and always with --no-open.
func ChildServeArgs(osArgs []string) []string {
	var out []string
	for _, a := range osArgs[min(1, len(osArgs)):] {
		name, _, _ := strings.Cut(a, "=")
		if !slices.Contains([]string{"--detach", "--stop", "--open", "--no-open"}, name) {
			out = append(out, a)
		}
	}
	if len(out) == 0 {
		out = []string{"serve"}
	}
	return append(out, "--no-open")
}

func HealthzURL(listenAddr, basePath string) string {
	addr := normalizeListenAddr(listenAddr)
	if host, port, err := net.SplitHostPort(addr); err == nil {
		if host == "" || host == "0.0.0.0" || host == "::" {
			host = "127.0.0.1"
		}
		addr = net.JoinHostPort(host, port)
	}
	prefix, _ := normalizeBasePath(basePath)
	return "http://" + addr + prefix + "/healthz"
}

func WritePID(path string, pid int) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("serve: pid dir: %w", err)
	}
	return os.WriteFile(path, []byte(strconv.Itoa(pid)+"\n"), 0o600)
}

func ReadPID(path string) (int, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0, fmt.Errorf("serve: invalid pid file %s: %w", path, err)
	}
	return pid, nil
}

func RunningPID(pidPath string) (int, bool) {
	pid, err := ReadPID(pidPath)
	if err != nil || !ProcessAlive(pid) {
		return 0, false
	}
	return pid, true
}

// ProcessAlive reports whether pid is a running process (zombies don't count).
func ProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	defer proc.Release()
	stat, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	return proc.Signal(syscall.Signal(0)) == nil && !strings.Contains(string(stat), ") Z ")
}

func WaitHealthy(url string, timeout time.Duration) error {
	client := &http.Client{Timeout: 500 * time.Millisecond}
	var last error
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		resp, err := client.Get(url)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			err = fmt.Errorf("status %d", resp.StatusCode)
		}
		last = err
	}
	return fmt.Errorf("serve: %s not ready: %w", url, last)
}

func StartDetached(cfg DetachConfig) (int, error) {
	if pid, ok := RunningPID(cfg.PIDPath); ok {
		return pid, fmt.Errorf("serve: already running (pid %d); stop it with agentusage serve --stop", pid)
	}
	if err := os.MkdirAll(filepath.Dir(cfg.LogPath), 0o755); err != nil {
		return 0, fmt.Errorf("serve: log dir: %w", err)
	}
	logFile, err := os.OpenFile(cfg.LogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, fmt.Errorf("serve: open log: %w", err)
	}
	defer logFile.Close()

	cmd := exec.Command(cfg.Executable, cfg.Args...)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.Env = append(os.Environ(), cfg.ExtraEnv...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("serve: detach start: %w", err)
	}
	pid := cmd.Process.Pid
	if err := WritePID(cfg.PIDPath, pid); err != nil {
		_ = cmd.Process.Kill()
		return 0, err
	}
	_ = cmd.Process.Release()
	if cfg.HealthURL != "" {
		if err := WaitHealthy(cfg.HealthURL, 10*time.Second); err != nil {
			_ = StopDetached(cfg.PIDPath)
			return 0, fmt.Errorf("%w\n  logs: %s", err, cfg.LogPath)
		}
	}
	return pid, nil
}

// StopDetached asks the recorded process to exit, kills it if it doesn't, and
// removes the pid file. It is not an error when nothing is running.
func StopDetached(pidPath string) error {
	pid, err := ReadPID(pidPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if ProcessAlive(pid) {
		proc, err := os.FindProcess(pid)
		if err != nil {
			return err
		}
		if proc.Signal(syscall.SIGTERM) != nil {
			_ = proc.Kill()
		}
		go proc.Wait() // reaps the process when it is our child
		if !waitGone(pid, 5*time.Second) {
			_ = proc.Kill()
			if !waitGone(pid, 2*time.Second) {
				return fmt.Errorf("serve: pid %d did not exit", pid)
			}
		}
	}
	_ = os.Remove(pidPath)
	return nil
}

func waitGone(pid int, timeout time.Duration) bool {
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if !ProcessAlive(pid) {
			return true
		}
	}
	return false
}
