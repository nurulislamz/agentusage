package copilot

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/nurulislamz/agentusage/internal/core"
)

func (p *Provider) readLocalQuotaFallback(copilotDir string, snap *core.UsageSnapshot) {
	if _, exists := snap.Metrics["premium_interactions_quota"]; exists {
		return
	}

	sessionDir := filepath.Join(copilotDir, "session-state")
	entries, err := os.ReadDir(sessionDir)
	if err != nil {
		return
	}

	var latestQuotaSnapshots map[string]quotaSnapshotEntry

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		evtData, err := os.ReadFile(filepath.Join(sessionDir, entry.Name(), "events.jsonl"))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(evtData), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var evt sessionEvent
			if json.Unmarshal([]byte(line), &evt) != nil || evt.Type != "assistant.usage" {
				continue
			}
			var usage assistantUsageData
			if json.Unmarshal(evt.Data, &usage) == nil && len(usage.QuotaSnapshots) > 0 {
				latestQuotaSnapshots = usage.QuotaSnapshots
			}
		}
	}

	if qs, ok := latestQuotaSnapshots["premium_interactions"]; ok {
		entitlement := float64(qs.EntitlementRequests)
		used := float64(qs.UsedRequests)
		remaining := entitlement - used
		if remaining < 0 {
			remaining = 0
		}
		snap.Metrics["premium_interactions_quota"] = core.Metric{
			Limit:     &entitlement,
			Used:      core.Float64Ptr(used),
			Remaining: core.Float64Ptr(remaining),
			Unit:      "requests",
			Window:    "billing-cycle",
		}
	}
}
