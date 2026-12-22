package cmd

import (
	"context"
	"sync/atomic"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/nurulislamz/agentusage/internal/daemon"
	"github.com/nurulislamz/agentusage/internal/tui"
)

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
