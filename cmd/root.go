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
	"os/exec"
	"os/signal"
	"slices"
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
	}, func(accountID string) { eng.Poll(ctx, accountID, true) }, func(accountID string) tea.Cmd {
		return reauthCmd(ctx, accountID)
	})
	_, err = tea.NewProgram(model, tea.WithContext(ctx), tea.WithoutSignalHandler(), tea.WithAltScreen(), tea.WithMouseCellMotion()).Run()
	if ctx.Err() != nil {
		return nil // stopped by a signal
	}
	return err
}

type reauthExec struct {
	in          io.Reader
	out, errOut io.Writer
	run         func(io.Reader, io.Writer, io.Writer) error
}

func (r *reauthExec) SetStdin(in io.Reader)   { r.in = in }
func (r *reauthExec) SetStdout(out io.Writer) { r.out = out }
func (r *reauthExec) SetStderr(err io.Writer) { r.errOut = err }
func (r *reauthExec) Run() error              { return r.run(r.in, r.out, r.errOut) }

func reauthCmd(ctx context.Context, id string) tea.Cmd {
	return tea.Exec(&reauthExec{run: func(in io.Reader, out, errOut io.Writer) error {
		err := runLogin(ctx, id, in, out, errOut)
		if err != nil && ctx.Err() == nil && onTerminal(out) {
			fmt.Fprintf(out, "\nre-auth failed: %v\nPress Enter to return to agentUsage...", err)
			_, _ = bufio.NewReader(in).ReadString('\n')
		}
		return err
	}}, func(err error) tea.Msg { return tui.ReauthDoneMsg{AccountID: id, Err: err} })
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
		Use:     "login <account>",
		Short:   "Sign agentusage in to an account for live quota",
		Example: "  agentusage login claude\n  agentusage login codex-work",
		Args:    cobra.ExactArgs(1),
		Long: `Signs agentusage in to an account: "claude", or an ID from 'agentusage list'.

For Claude, Codex and Cursor this is agentusage's own sign-in. It is stored in
agentusage's credentials.json and renewed automatically, independently of the
CLI's own login. For Antigravity it signs in the agy CLI.

Open the printed link in any browser and approve. Works on headless machines.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runLogin(cmd.Context(), args[0], cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
}

func runLogin(ctx context.Context, id string, in io.Reader, out, errOut io.Writer) error {
	if id == "claude" {
		return runClaudeLogin(ctx, in, out)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	accts := providers.Accounts(cfg)
	i := slices.IndexFunc(accts, func(a core.AccountConfig) bool { return a.ID == id })
	if i < 0 {
		return fmt.Errorf("unknown account %q (see `agentusage list`)", id)
	}
	switch accts[i].Provider {
	case "claude_code":
		return runClaudeLogin(ctx, in, out)
	case "antigravity":
		spec, err := providers.AntigravityLogin(accts[i])
		if err != nil {
			return err
		}
		cmd := exec.CommandContext(ctx, cmp.Or(providers.FindBinary(spec.Name), spec.Name), spec.Args...)
		cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = append(os.Environ(), spec.Env...), in, out, errOut
		return cmd.Run()
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	login, err := providers.StartWebLogin(ctx, accts[i])
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Open this link in a browser and approve access:\n\n  %s\n\n", login.URL)
	if login.Code != "" {
		fmt.Fprintf(out, "Enter this code on the page: %s\n\n", login.Code)
	}
	fmt.Fprintln(out, "Waiting for your approval...")
	if err := login.Wait(ctx); err != nil {
		return err
	}
	fmt.Fprintf(out, "Signed in. Token saved to %s (renews automatically)\n", config.CredentialsPath())
	return nil
}

func runClaudeLogin(parent context.Context, in io.Reader, out io.Writer) error {
	login := providers.NewClaudeLogin()
	fmt.Fprintf(out, "Open this link in a browser and approve access:\n\n  %s\n\nPaste the code shown after approving: ", login.URL)
	code, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && code == "" {
		return fmt.Errorf("reading code: %w", err)
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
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
}

func newLogoutCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "logout <account>",
		Short: "Remove agentusage's own sign-in to an account",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			if id == "claude" {
				id = providers.ClaudeSignIn
			}
			creds, err := config.LoadCredentials()
			if err != nil {
				return err
			}
			if _, ok := creds.OAuth[id]; !ok {
				return fmt.Errorf("agentusage has no sign-in of its own for %q", args[0])
			}
			if err := config.DeleteOAuthToken(id); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Removed agentusage's sign-in to %s. (The CLI's own login is unaffected.)\n", id)
			return nil
		},
	}
}
