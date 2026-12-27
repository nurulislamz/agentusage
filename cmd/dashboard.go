package cmd

import (
	"context"
	"log"
	"os"
	"os/signal"
	"sync/atomic"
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
	dispatcher := &SnapshotDispatcher{}

	model.SetOnRefresh(func(req tui.RefreshRequest) uint64 {
		return dispatcher.Refresh(ctx, viewRuntime, req)
	})

	program = tea.NewProgram(model, tea.WithAltScreen(), tea.WithMouseCellMotion(), tea.WithFPS(30))
	dispatcher.bind(program)

	daemon.StartBroadcaster(
		ctx,
		viewRuntime,
		interval,
		dispatcher.Dispatch,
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

type SnapshotDispatcher struct {
	program *tea.Program
	nextID  atomic.Uint64
	SendMsg func(tea.Msg)
}

func (d *SnapshotDispatcher) bind(program *tea.Program) {
	d.program = program
	if program != nil {
		d.SendMsg = program.Send
	}
}

func (d *SnapshotDispatcher) Dispatch(frame daemon.SnapshotFrame) {
	requestID := d.nextID.Add(1)
	d.send(frame, requestID)
}

func (d *SnapshotDispatcher) Refresh(ctx context.Context, rt *daemon.ViewRuntime, req tui.RefreshRequest) uint64 {
	requestID := d.nextID.Add(1)
	go func() {
		d.send(rt.Refresh(ctx, req.AccountID), requestID)
	}()
	return requestID
}

func (d *SnapshotDispatcher) send(frame daemon.SnapshotFrame, requestID uint64) {
	if d == nil {
		return
	}
	sendFn := d.SendMsg
	if sendFn == nil && d.program != nil {
		sendFn = d.program.Send
	}
	if sendFn == nil {
		return
	}
	sendFn(tui.SnapshotsMsg{
		Snapshots: frame.Snapshots,
		RequestID: requestID,
	})
}
