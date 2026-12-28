package cmd

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/daemon"
	"github.com/nurulislamz/agentusage/internal/theme"
	"github.com/nurulislamz/agentusage/internal/tui"
)

func runDashboard(cfg config.Config) {
	verbose := core.DebugEnabled()

	if err := theme.LoadThemes(config.ConfigDir()); err != nil && verbose {
		log.Printf("theme load: %v", err)
	}
	theme.SetThemeByName(cfg.Theme)

	interval := time.Duration(cfg.UI.RefreshIntervalSeconds) * time.Second

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	model := tui.NewModel(cfg)
	viewRuntime := daemon.NewViewRuntime(daemon.ResolveSocketPath(), verbose)

	var program *tea.Program
	model.SetOnRefresh(func(req tui.RefreshRequest) {
		go func() {
			program.Send(tui.SnapshotsMsg{Snapshots: viewRuntime.Refresh(ctx, req.AccountID).Snapshots})
		}()
	})

	program = tea.NewProgram(model, tea.WithAltScreen(), tea.WithMouseCellMotion(), tea.WithFPS(30))

	daemon.StartBroadcaster(
		ctx,
		viewRuntime,
		interval,
		func(frame daemon.SnapshotFrame) { program.Send(tui.SnapshotsMsg{Snapshots: frame.Snapshots}) },
		func(state daemon.DaemonState) { program.Send(state) },
	)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		cancel()
		program.Quit()
		time.Sleep(200 * time.Millisecond)
		os.Exit(0)
	}()

	if _, err := program.Run(); err != nil {
		log.SetOutput(os.Stderr)
		log.Fatalf("TUI error: %v", err)
	}
}
