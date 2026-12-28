package cmd

import (
	"fmt"
	"os"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/version"
	"github.com/spf13/cobra"
)

func NewRootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:     "agentusage",
		Aliases: []string{"agu"},
		Short:   "agentUsage is a terminal dashboard for monitoring AI coding tool quotas.",
		Version: version.Version,
		Run: func(_ *cobra.Command, _ []string) {
			// Loaded here rather than in main so an unreadable config only fails
			// the dashboard. Subcommands load their own config, and help keeps working.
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
		&cobra.Group{ID: "everyday", Title: "Everyday Commands:"},
		&cobra.Group{ID: "admin", Title: "Advanced Service Administration:"},
	)

	for _, c := range []*cobra.Command{
		newListCommand(),
		newGetCommand(),
		newDoctorCommand(),
		newServeCommand(),
		newLoginCommand(),
		newLogoutCommand(),
	} {
		c.GroupID = "everyday"
		root.AddCommand(c)
	}

	daemonCmd := newDaemonCommand()
	daemonCmd.GroupID = "admin"
	root.AddCommand(daemonCmd)

	root.InitDefaultHelpCmd()
	return root
}
