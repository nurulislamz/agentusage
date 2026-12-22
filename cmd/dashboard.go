package cmd

import (
	"context"
	"log"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/nurulislamz/agentusage/internal/appupdate"
	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/daemon"
	"github.com/nurulislamz/agentusage/internal/theme"
	"github.com/nurulislamz/agentusage/internal/tui"
	"github.com/nurulislamz/agentusage/internal/version"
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

	socketPath := daemon.ResolveSocketPath()

	viewRuntime := daemon.NewViewRuntime(
		nil,
		socketPath,
		verbose,
	)

	var program *tea.Program
	dispatcher := &SnapshotDispatcher{}

	model.SetOnRefresh(func(req tui.RefreshRequest) uint64 {
		return dispatcher.Refresh(ctx, viewRuntime, req)
	})

	program = tea.NewProgram(model, tea.WithAltScreen(), tea.WithMouseCellMotion(), tea.WithFPS(30))
	dispatcher.bind(program)

	go func() {
		RunStartupUpdateCheck(
			ctx,
			strings.TrimSpace(version.Version),
			1200*time.Millisecond,
			verbose,
			appupdate.Check,
			func(msg tui.AppUpdateMsg) {
				if program == nil {
					return
				}
				program.Send(msg)
			},
		)
	}()

	daemon.StartBroadcaster(
		ctx,
		viewRuntime,
		interval,
		func(frame daemon.SnapshotFrame) {
			dispatcher.Dispatch(frame)
		},
		func(state daemon.DaemonState) {
			program.Send(mapDaemonState(state))
		},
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

type appUpdateCheckFunc func(context.Context, appupdate.CheckOptions) (appupdate.Result, error)

func RunStartupUpdateCheck(
	ctx context.Context,
	currentVersion string,
	timeout time.Duration,
	debug bool,
	checkFn appUpdateCheckFunc,
	sendFn func(tui.AppUpdateMsg),
) {
	if checkFn == nil || sendFn == nil {
		return
	}

	result, err := checkFn(ctx, appupdate.CheckOptions{
		CurrentVersion: strings.TrimSpace(currentVersion),
		Timeout:        timeout,
	})
	if err != nil {
		if debug {
			log.Printf("app update check failed: %v", err)
		}
		return
	}
	if !result.UpdateAvailable {
		return
	}

	sendFn(tui.AppUpdateMsg{
		CurrentVersion: result.CurrentVersion,
		LatestVersion:  result.LatestVersion,
		UpgradeHint:    result.UpgradeHint,
	})
}

func mapDaemonState(s daemon.DaemonState) tui.DaemonStatusMsg {
	statusMap := map[daemon.DaemonStatus]tui.DaemonStatus{
		daemon.DaemonStatusUnknown:      tui.DaemonConnecting,
		daemon.DaemonStatusConnecting:   tui.DaemonConnecting,
		daemon.DaemonStatusNotInstalled: tui.DaemonNotInstalled,
		daemon.DaemonStatusStarting:     tui.DaemonStarting,
		daemon.DaemonStatusRunning:      tui.DaemonRunning,
		daemon.DaemonStatusOutdated:     tui.DaemonOutdated,
		daemon.DaemonStatusError:        tui.DaemonError,
	}
	tuiStatus, ok := statusMap[s.Status]
	if !ok {
		tuiStatus = tui.DaemonError
	}
	return tui.DaemonStatusMsg{
		Status:      tuiStatus,
		Message:     s.Message,
		InstallHint: s.InstallHint,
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
		var frame daemon.SnapshotFrame
		if req.AccountID != "" {
			frame = rt.RefreshAccount(ctx, req.AccountID)
		} else {
			frame = rt.Refresh(ctx)
		}
		d.send(frame, requestID)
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
