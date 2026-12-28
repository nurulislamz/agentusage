package cmd

import (
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/webserve"
)

func newServeCommand() *cobra.Command {
	var opts webserve.Options
	var open, noOpen, detach, stop bool
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Serve a local web dashboard for current usage snapshots",
		Long: `Start a local HTTP server with a browser dashboard of the same usage snapshots
the terminal UI shows.

By default the server binds to 127.0.0.1:8080 and opens your browser. It polls the
providers itself and shares the readings with every other running agentusage.
--source direct keeps them to itself, and --source daemon leaves polling to the others.

Pass --base-path /agentusage (or AGENTUSAGE_SERVE_BASE_PATH) when a reverse proxy
exposes the dashboard under a URL prefix (Tailscale Serve --set-path=/agentusage).
UI assets and /api/v1/* are then served under that prefix.

Pass --detach to run in the background (pid + log under the agentusage state dir).
Stop that process with --stop. --detach and --stop are mutually exclusive.

Security: without AGENTUSAGE_SERVE_TOKEN the server refuses to bind a non-loopback
interface unless you pass --allow-public.`,
		Example: `  agentusage serve
  agentusage serve --demo
  agentusage serve --listen 127.0.0.1:9090 --no-open
  agentusage serve --listen 127.0.0.1:8088 --base-path /agentusage --no-open
  agentusage serve --listen 127.0.0.1:8088 --base-path /agentusage --detach
  agentusage serve --stop
  AGENTUSAGE_SERVE_TOKEN=s3cret agentusage serve --listen :8080`,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			if stop {
				return stopServe(out)
			}
			cfg, err := config.Load()
			if err != nil {
				fmt.Fprintln(cmd.ErrOrStderr(), "warning: using the default settings:", err)
			}
			opts.Config, opts.Version, opts.AuthToken = cfg, Version, os.Getenv("AGENTUSAGE_SERVE_TOKEN")
			opts.ListenAddr = core.FirstNonEmpty(opts.ListenAddr, cfg.Serve.ListenAddr)
			opts.BasePath = core.FirstNonEmpty(opts.BasePath, os.Getenv("AGENTUSAGE_SERVE_BASE_PATH"), cfg.Serve.BasePath)
			srv, err := webserve.New(opts)
			if err != nil {
				return err
			}
			defer srv.Close()
			if pid, _ := runningPID("serve"); detach && pid > 0 {
				return fmt.Errorf("serve: already running (pid %d); stop it with agentusage serve --stop", pid)
			}
			ln, err := net.Listen("tcp", srv.ListenAddr)
			if err != nil {
				return err
			}
			addr := ln.Addr().String()
			url := dashboardURL(addr, srv.BasePath)
			if detach {
				_ = ln.Close() // for the other process
				return detachServe(out, addr, url)
			}

			log.SetOutput(os.Stderr)
			ctx, stopSignals := untilSignal()
			defer stopSignals()
			auth := "disabled"
			if srv.AuthToken != "" {
				auth = "bearer-token"
			}
			fmt.Fprintf(out, "agentUsage web dashboard listening on %s\n  source=%s  auth=%s\n  press Ctrl+C to stop\n", url, srv.Source, auth)
			if !noOpen && (open || !cmd.Flags().Changed("open") && onTerminal(out)) {
				go func() {
					if err := exec.Command("xdg-open", url).Run(); err != nil {
						core.Tracef("opening the browser: %v", err)
					}
				}()
			}
			return srv.Serve(ctx, ln)
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&opts.ListenAddr, "listen", "", "TCP address to listen on (default 127.0.0.1:8080)")
	fl.StringVar(&opts.BasePath, "base-path", "", "URL prefix for reverse proxies (e.g. /agentusage); empty means /")
	fl.StringVar(&opts.Source, "source", "auto", "collection source: auto, direct, or daemon")
	fl.BoolVar(&opts.Demo, "demo", false, "Serve synthetic snapshots (no sign-ins required)")
	fl.BoolVar(&open, "open", false, "Open the dashboard in the default browser")
	fl.BoolVar(&noOpen, "no-open", false, "Do not open a browser")
	fl.BoolVar(&opts.AllowPublic, "allow-public", false, "Allow binding a non-loopback interface without AGENTUSAGE_SERVE_TOKEN")
	fl.BoolVar(&detach, "detach", false, "Run the dashboard in the background")
	fl.BoolVar(&stop, "stop", false, "Stop a dashboard started with --detach")
	cmd.MarkFlagsMutuallyExclusive("detach", "stop")
	return cmd
}

// dashboardURL is the page's address for a browser on this machine.
func dashboardURL(addr, basePath string) string {
	host, port, _ := net.SplitHostPort(addr)
	if host == "" || net.ParseIP(host).IsUnspecified() {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + basePath + "/"
}

// detachServe runs this same command in the background, and waits until it
// answers.
func detachServe(out io.Writer, addr, url string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	logPath := filepath.Join(config.StateDir(), "serve.log")
	if err := os.MkdirAll(config.StateDir(), 0o700); err != nil {
		return err
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	args := slices.DeleteFunc(slices.Clone(os.Args[1:]), func(arg string) bool { return strings.HasPrefix(arg, "--detach") })
	child := exec.Command(exe, append(args, "--no-open", "--listen", addr)...) // the last --listen counts
	child.Stdout, child.Stderr = logFile, logFile
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := child.Start(); err != nil {
		return err
	}
	if err := writePID("serve", child.Process.Pid); err != nil {
		_ = child.Process.Kill()
		return err
	}
	exited := make(chan error, 1)
	go func() { exited <- child.Wait() }()
	client := http.Client{Timeout: time.Second}
	for range 200 {
		select {
		case err := <-exited:
			return fmt.Errorf("serve: it stopped right away: %v\n  logs: %s", err, logPath)
		case <-time.After(50 * time.Millisecond):
		}
		if resp, err := client.Get(url + "healthz"); err == nil {
			_ = resp.Body.Close()
			fmt.Fprintf(out, "agentUsage web dashboard detached pid=%d\n  %s\n  logs: %s\n  stop with: agentusage serve --stop\n", child.Process.Pid, url, logPath)
			return nil
		}
	}
	_ = child.Process.Kill()
	return fmt.Errorf("serve: no answer from %s\n  logs: %s", url, logPath)
}

func stopServe(out io.Writer) error {
	pid, _ := runningPID("serve")
	if pid == 0 {
		fmt.Fprintln(out, "agentUsage web dashboard is not running")
		return nil
	}
	_ = syscall.Kill(pid, syscall.SIGTERM)
	for i := 0; ; i++ {
		if left, _ := runningPID("serve"); left == 0 {
			_ = os.Remove(pidPath("serve"))
			fmt.Fprintf(out, "stopped agentUsage web dashboard (pid %d)\n", pid)
			return nil
		} else if i == 200 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		} else if i == 240 {
			return fmt.Errorf("serve: pid %d did not exit", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// pidPath is the file that names the process of a command, "serve --detach" or
// "daemon", and its version.
func pidPath(command string) string { return filepath.Join(config.StateDir(), command+".pid") }

func writePID(command string, pid int) error {
	return core.WriteFileAtomic(pidPath(command), fmt.Appendf(nil, "%d %s\n", pid, Version))
}

// runningPID returns the process that runs a command, or 0. The file may be
// left over, and its number in use by another program.
func runningPID(command string) (pid int, version string) {
	data, _ := os.ReadFile(pidPath(command))
	_, _ = fmt.Sscan(string(data), &pid, &version)
	args, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if !strings.Contains(string(args), "\x00"+command+"\x00") {
		return 0, ""
	}
	return pid, version
}
