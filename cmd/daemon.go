package cmd

import (
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/daemon"
	"github.com/spf13/cobra"
)

func newDaemonCommand() *cobra.Command {
	var (
		socketPath    string
		snapshotsPath string
		interval      time.Duration
		pollInterval  time.Duration
		verbose       bool
	)

	runDaemon := func(_ *cobra.Command, _ []string) error {
		cfgFile, loadErr := config.Load()
		if loadErr != nil {
			log.Printf("warning: failed to load config, using defaults: %v", loadErr)
			cfgFile = config.DefaultConfig()
		}

		resolvedInterval := interval
		if resolvedInterval <= 0 {
			resolvedInterval = time.Duration(cfgFile.UI.RefreshIntervalSeconds) * time.Second
		}
		if resolvedInterval <= 0 {
			resolvedInterval = 30 * time.Second
		}

		resolvedPoll := pollInterval
		if resolvedPoll <= 0 {
			resolvedPoll = resolvedInterval
		}

		return daemon.RunServer(daemon.Config{
			SnapshotsPath: strings.TrimSpace(snapshotsPath),
			SocketPath:    strings.TrimSpace(socketPath),
			PollInterval:  resolvedPoll,
			Verbose:       verbose,
		})
	}

	cmd := &cobra.Command{
		Use:     "daemon",
		GroupID: "admin",
		Short:   "Manage the background daemon",
		Long:    "Start the background daemon that polls providers and keeps the latest snapshot per account.",
		Example: strings.Join([]string{
			"  agentusage daemon",
			"  agentusage daemon run",
			"  agentusage daemon --verbose",
			"  agentusage daemon install",
			"  agentusage daemon status",
			"  agentusage daemon uninstall",
		}, "\n"),
		RunE: runDaemon,
	}

	defaultSocketPath, _ := config.DefaultSocketPath()
	defaultSnapshotsPath, _ := config.DefaultSnapshotsPath()

	cmd.PersistentFlags().StringVar(&socketPath, "socket-path", defaultSocketPath, "path to daemon unix socket")
	addDaemonRunFlags(cmd, &snapshotsPath, &interval, &pollInterval, &verbose, defaultSnapshotsPath)

	runCmd := newDaemonRunCommand(runDaemon)
	addDaemonRunFlags(runCmd, &snapshotsPath, &interval, &pollInterval, &verbose, defaultSnapshotsPath)
	cmd.AddCommand(runCmd)
	cmd.AddCommand(newDaemonInstallCommand())
	cmd.AddCommand(newDaemonUninstallCommand())
	cmd.AddCommand(newDaemonStatusCommand())

	return cmd
}

func addDaemonRunFlags(
	cmd *cobra.Command,
	snapshotsPath *string,
	interval *time.Duration,
	pollInterval *time.Duration,
	verbose *bool,
	defaultSnapshotsPath string,
) {
	cmd.Flags().StringVar(snapshotsPath, "snapshots-path", defaultSnapshotsPath, "path to latest snapshots JSON file")
	cmd.Flags().DurationVar(interval, "interval", 0, "default poller interval (0 uses config or 30s)")
	cmd.Flags().DurationVar(pollInterval, "poll-interval", 0, "provider poll interval override (0 uses --interval)")
	cmd.Flags().BoolVar(verbose, "verbose", false, "enable daemon logs")
}

func newDaemonRunCommand(runE func(cmd *cobra.Command, args []string) error) *cobra.Command {
	return &cobra.Command{
		Use:   "run",
		Short: "Run the daemon server",
		RunE:  runE,
	}
}

func newDaemonInstallCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "install",
		Short: "Install the daemon as a system service",
		RunE: func(cmd *cobra.Command, _ []string) error {
			socketPath, _ := cmd.Flags().GetString("socket-path")
			manager, err := daemon.NewServiceManager(socketPath)
			if err == nil {
				err = manager.Install()
			}
			if err != nil {
				return err
			}
			fmt.Println("daemon service installed")
			return nil
		},
	}
}

func newDaemonUninstallCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "uninstall",
		Short: "Uninstall the daemon system service",
		RunE: func(cmd *cobra.Command, _ []string) error {
			socketPath, _ := cmd.Flags().GetString("socket-path")
			manager, err := daemon.NewServiceManager(socketPath)
			if err == nil {
				err = manager.Uninstall()
			}
			if err != nil {
				return err
			}
			fmt.Println("daemon service uninstalled")
			return nil
		},
	}
}

func newDaemonStatusCommand() *cobra.Command {
	var details bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show daemon status",
		RunE: func(cmd *cobra.Command, _ []string) error {
			socketPath, _ := cmd.Flags().GetString("socket-path")
			return daemon.ServiceStatus(cmd.Context(), strings.TrimSpace(socketPath), details)
		},
	}
	cmd.Flags().BoolVar(&details, "details", false, "include verbose startup diagnostics")
	return cmd
}
