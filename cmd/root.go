// Package cmd is the command line.
package cmd

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"text/tabwriter"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/engine"
	"github.com/nurulislamz/agentusage/internal/providers"
	"github.com/nurulislamz/agentusage/internal/tui"
)

// The Makefile and the Dockerfile set these.
var (
	Version    = "dev"
	CommitHash = "unknown"
	BuildDate  = "unknown"
)

func NewRootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:     "agentusage",
		Aliases: []string{"agu"},
		Short:   "agentUsage is a terminal dashboard for monitoring AI coding tool quotas.",
		Version: Version,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true
			return runDashboard()
		},
	}
	root.CompletionOptions.DisableDefaultCmd = true
	root.AddGroup(
		&cobra.Group{ID: "everyday", Title: "Everyday Commands:"},
		&cobra.Group{ID: "admin", Title: "Advanced Service Administration:"},
	)
	for _, c := range []*cobra.Command{
		newListCommand(), newGetCommand(), newDoctorCommand(), newServeCommand(), newLoginCommand(), newLogoutCommand(), newDaemonCommand(),
	} {
		c.GroupID = cmp.Or(c.GroupID, "everyday")
		root.AddCommand(c)
	}
	return root
}

func runDashboard() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("%w\nMove that file aside to start from the defaults", err)
	}
	ctx, stop := untilSignal()
	defer stop()
	eng := engine.New(config.SnapshotsPath(), cfg.Interval())
	defer eng.Close()
	go eng.Run(ctx)
	model := tui.New(cfg, func() (config.Config, []core.UsageSnapshot) {
		if fresh, err := config.Load(); err == nil {
			cfg = fresh
		}
		return cfg, eng.Snapshots(cfg)
	}, func(accountID string) { eng.Poll(ctx, accountID, true) })
	_, err = tea.NewProgram(model, tea.WithContext(ctx), tea.WithoutSignalHandler(), tea.WithAltScreen()).Run()
	if ctx.Err() != nil {
		return nil // stopped by a signal
	}
	return err
}

// untilSignal returns a context that ends when the program is asked to stop.
// Asking twice stops it at once.
func untilSignal() (context.Context, context.CancelFunc) {
	signals := []os.Signal{syscall.SIGINT, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) { // nohup ignores it
		signals = append(signals, syscall.SIGHUP)
	}
	ctx, stop := signal.NotifyContext(context.Background(), signals...)
	context.AfterFunc(ctx, stop)
	return ctx, stop
}

func onTerminal(out io.Writer) bool {
	f, ok := out.(*os.File)
	return ok && term.IsTerminal(f.Fd())
}

func writeJSON(out io.Writer, v any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func newTable(out io.Writer) *tabwriter.Writer { return tabwriter.NewWriter(out, 0, 0, 2, ' ', 0) }

func newLoginCommand() *cobra.Command {
	return &cobra.Command{
		Use:       "login claude",
		Short:     "Sign agentusage in to Claude for live 5h/7d quota",
		Args:      cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		ValidArgs: []string{"claude"},
		Long: `Signs agentusage in to your Claude account with its own OAuth token
(scope user:profile, read-only usage access). The token is stored in
agentusage's credentials.json and renewed automatically, independently of
the Claude Code CLI's own login.

Open the printed link in any browser, approve, and paste the code shown
back here. Works on headless machines.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			login, out := providers.NewClaudeLogin(), cmd.OutOrStdout()
			fmt.Fprintf(out, "Open this link in a browser and approve access:\n\n  %s\n\nPaste the code shown after approving: ", login.URL)
			code, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
			if err != nil && code == "" {
				return fmt.Errorf("reading code: %w", err)
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			token, err := login.Complete(ctx, code)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "\nSigned in. Token saved to %s", config.CredentialsPath())
			if token.ExpiresAt != "" {
				fmt.Fprintf(out, " (renews automatically; current token valid until %s)", token.ExpiresAt)
			}
			fmt.Fprintln(out, "\nIt is used from the next poll on; no restart needed.")
			return nil
		},
	}
}

func newLogoutCommand() *cobra.Command {
	return &cobra.Command{
		Use:       "logout claude",
		Short:     "Remove agentusage's Claude sign-in",
		Args:      cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		ValidArgs: []string{"claude"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := config.DeleteOAuthToken(providers.ClaudeSignIn); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Removed agentusage's Claude sign-in. (Claude Code's own login is unaffected.)")
			return nil
		},
	}
}
