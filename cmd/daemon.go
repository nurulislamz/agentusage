package cmd

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/engine"
)

const daemonUnit = "agentusage-telemetry.service"

func newDaemonCommand() *cobra.Command {
	var snapshotsPath string
	var interval time.Duration
	var verbose, details bool
	run := func(cmd *cobra.Command, _ []string) error {
		log.SetOutput(cmd.ErrOrStderr())
		core.Debug = core.Debug || verbose
		cfg, err := config.Load()
		if err != nil {
			log.Printf("warning: using the default settings: %v", err)
		}
		if interval <= 0 {
			interval = cfg.Interval()
		}
		if err := writePID("daemon", os.Getpid()); err != nil {
			log.Printf("warning: %v", err)
		}
		ctx, stop := untilSignal()
		defer stop()
		eng := engine.New(core.FirstNonEmpty(snapshotsPath, config.SnapshotsPath()), interval)
		defer eng.Close()
		eng.Run(ctx)
		return nil
	}
	cmd := &cobra.Command{
		Use:     "daemon",
		GroupID: "admin",
		Short:   "Manage the background daemon",
		Long:    "Poll the providers in the background, so that the readings are up to date when a dashboard opens.",
		Example: `  agentusage daemon
  agentusage daemon run
  agentusage daemon --verbose
  agentusage daemon install
  agentusage daemon status
  agentusage daemon uninstall`,
		RunE: run,
	}
	fl := cmd.PersistentFlags()
	fl.StringVar(&snapshotsPath, "snapshots-path", config.SnapshotsPath(), "path to latest snapshots JSON file")
	fl.DurationVar(&interval, "interval", 0, "provider poll interval (0 uses the settings)")
	fl.BoolVar(&verbose, "verbose", false, "enable daemon logs")
	fl.String("socket-path", "", "") // services installed by earlier versions pass it
	_ = fl.MarkHidden("socket-path")

	status := &cobra.Command{
		Use:   "status",
		Short: "Show daemon status",
		RunE: func(cmd *cobra.Command, _ []string) error {
			daemonStatus(cmd.OutOrStdout(), details)
			return nil
		},
	}
	status.Flags().BoolVar(&details, "details", false, "include the service's state and log")
	cmd.AddCommand(
		&cobra.Command{Use: "run", Short: "Run the daemon", RunE: run},
		&cobra.Command{
			Use:   "install",
			Short: "Install the daemon as a system service",
			RunE: func(cmd *cobra.Command, _ []string) error {
				exe, err := os.Executable()
				if err == nil {
					err = installDaemon(exe)
				}
				if err == nil {
					fmt.Fprintln(cmd.OutOrStdout(), "daemon service installed")
				}
				return err
			},
		},
		&cobra.Command{
			Use:   "uninstall",
			Short: "Uninstall the daemon system service",
			RunE: func(cmd *cobra.Command, _ []string) error {
				_ = systemctl("disable", "--now", daemonUnit) // it may be gone already
				if err := os.Remove(unitPath()); err != nil && !os.IsNotExist(err) {
					return err
				}
				_ = systemctl("daemon-reload")
				fmt.Fprintln(cmd.OutOrStdout(), "daemon service uninstalled")
				return nil
			},
		},
		status,
	)
	return cmd
}

func unitPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "systemd", "user", daemonUnit)
}

func systemctl(args ...string) error {
	out, err := exec.Command("systemctl", append([]string{"--user"}, args...)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl --user %s: %w (%s)", strings.Join(args, " "), err, bytes.TrimSpace(out))
	}
	return nil
}

// installDaemon makes exe a systemd user service, or updates and restarts it.
func installDaemon(exe string) error {
	if strings.Contains(exe, "/go-build") || strings.HasPrefix(exe, os.TempDir()) {
		return fmt.Errorf("refusing to install the service from %s, a temporary build: use `make install`", exe)
	}
	unit := `[Unit]
Description=agentUsage Telemetry Daemon
After=default.target

[Service]
Type=simple
Environment=PATH=%h/.local/bin:%h/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
ExecStart=` + exe + ` daemon run
Restart=always
RestartSec=2
WorkingDirectory=%h

[Install]
WantedBy=default.target
`
	if err := os.MkdirAll(filepath.Dir(unitPath()), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(unitPath(), []byte(unit), 0o644); err != nil {
		return err
	}
	// "enable --now" would leave the old binary running.
	for _, args := range [][]string{{"daemon-reload"}, {"enable", daemonUnit}, {"restart", daemonUnit}} {
		if err := systemctl(args...); err != nil {
			return err
		}
	}
	return nil
}

func daemonStatus(out io.Writer, details bool) {
	installed, running := "no (agentusage daemon install)", "no"
	if core.FileExists(unitPath()) {
		installed = "yes (" + unitPath() + ")"
	}
	if pid, version := runningPID("daemon"); pid > 0 {
		running = fmt.Sprintf("yes (pid %d, version %s)", pid, version)
	}
	updated := "never"
	if info, err := os.Stat(config.SnapshotsPath()); err == nil {
		updated = time.Since(info.ModTime()).Round(time.Second).String() + " ago"
	}
	fmt.Fprintf(out, "agentUsage daemon\n  Installed: %s\n  Running: %s\n  Snapshots: %s, updated %s\n", installed, running, config.SnapshotsPath(), updated)
	if !details {
		fmt.Fprintln(out, "\nRerun with --details for the service's state and log.")
		return
	}
	for _, command := range []string{"systemctl --user status --no-pager --lines=0 " + daemonUnit, "journalctl --user --no-pager --lines=50 --unit=" + daemonUnit} {
		args := strings.Fields(command)
		text, err := exec.Command(args[0], args[1:]...).CombinedOutput()
		if len(text) == 0 && err != nil {
			text = []byte(err.Error())
		}
		fmt.Fprintf(out, "\n$ %s\n%s\n", command, bytes.TrimSpace(text))
	}
}
