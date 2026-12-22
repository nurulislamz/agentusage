package cmd

import (
	"fmt"
	"io"
	"log"
	"os"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/version"
	"github.com/spf13/cobra"
)

// Execute runs the agentusage CLI and exits non-zero on failure.
func Execute() {
	core.EnsureUserLocalBinOnPATH()

	if core.DebugEnabled() {
		log.SetOutput(os.Stderr)
	} else {
		log.SetOutput(io.Discard)
	}

	root := NewRootCommand()

	if err := root.Execute(); err != nil {
		os.Exit(1)
	}
}

func NewRootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:     "agentusage",
		Aliases: []string{"agu", "openusage"},
		Short:   "agentUsage is a terminal dashboard for monitoring AI coding tool quotas.",
		Version: version.Version,
		Run: func(_ *cobra.Command, _ []string) {
			// Loaded here rather than in Execute so an unreadable config only fails
			// the dashboard. Subcommands load their own config, and the ones that
			// do not need it (help) keep
			// working — including the ones you reach for to dig yourself out.
			cfg, err := config.Load()
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error loading config: %v\n", err)
				fmt.Fprintf(os.Stderr, "Config path: %s\n", config.ConfigPath())
				fmt.Fprintf(os.Stderr, "Move that file aside to start from defaults.\n")
				os.Exit(1)
			}
			runDashboard(cfg)
		},
	}

	root.CompletionOptions.DisableDefaultCmd = true

	root.AddGroup(
		&cobra.Group{
			ID:    "everyday",
			Title: "Everyday Commands:",
		},
		&cobra.Group{
			ID:    "admin",
			Title: "Advanced Service Administration:",
		},
	)

	listCmd := newListCommand()
	listCmd.GroupID = "everyday"
	root.AddCommand(listCmd)

	getCmd := newGetCommand()
	getCmd.GroupID = "everyday"
	root.AddCommand(getCmd)

	doctorCmd := NewDoctorCommand()
	doctorCmd.GroupID = "everyday"
	root.AddCommand(doctorCmd)

	serveCmd := NewServeCommand()
	serveCmd.GroupID = "everyday"
	root.AddCommand(serveCmd)

	loginCmd := newLoginCommand()
	loginCmd.GroupID = "everyday"
	root.AddCommand(loginCmd)

	logoutCmd := newLogoutCommand()
	logoutCmd.GroupID = "everyday"
	root.AddCommand(logoutCmd)

	daemonCmd := newDaemonCommand()
	daemonCmd.GroupID = "admin"
	root.AddCommand(daemonCmd)

	root.InitDefaultHelpCmd()

	return root
}
