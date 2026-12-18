package webserve

import (
	"context"
	"fmt"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/daemon"
	"github.com/nurulislamz/agentusage/internal/export"
)

func (c *collector) fetchSnapshots(ctx context.Context, refresh bool, accountID string) ([]core.UsageSnapshot, string, error) {
	if c.snapshotFetch != nil {
		return c.snapshotFetch(ctx, refresh, accountID)
	}
	if c.demo {
		return demoSnapshots(c.now()), "demo", nil
	}

	cfg := configOrDefault(c.opts)
	tw := core.ParseTimeWindow(cfg.Data.TimeWindow)

	if c.source != export.SourceDirect && c.rt != nil {
		var frame daemon.SnapshotFrame
		if refresh {
			if accountID != "" {
				frame = c.rt.RefreshAccountForWindow(ctx, accountID, tw)
			} else {
				frame = c.rt.RefreshForWindow(ctx, tw)
			}
		} else {
			frame = c.rt.ReadWithFallbackForWindow(ctx, tw)
		}
		if len(frame.Snapshots) > 0 && daemon.SnapshotsHaveUsableData(frame.Snapshots) {
			if c.enrich != nil {
				c.enrich(ctx, frame.Snapshots, accountID)
			}
			return snapshotList(frame.Snapshots), "daemon", nil
		}
	}

	snaps, resolved, err := export.Collect(ctx, c.source)
	if err != nil {
		return nil, "", fmt.Errorf("serve: collecting snapshots: %w", err)
	}
	snapMap := make(map[string]core.UsageSnapshot, len(snaps))
	for _, s := range snaps {
		if s.AccountID != "" {
			snapMap[s.AccountID] = s
		}
	}
	if c.enrich != nil {
		c.enrich(ctx, snapMap, accountID)
	}
	return snapshotList(snapMap), string(resolved), nil
}

// snapshotList flattens a snapshot map in account-ID order; display order is
// applied later by view.Visible.
func snapshotList(m map[string]core.UsageSnapshot) []core.UsageSnapshot {
	out := make([]core.UsageSnapshot, 0, len(m))
	for _, id := range core.SortedStringKeys(m) {
		out = append(out, m[id])
	}
	return out
}
