package gemini_cli

import (
	"strings"

	"github.com/nurulislamz/agentusage/internal/core"
)

func (p *Provider) readLocalQuotaLimitFallback(tmpDir string, snap *core.UsageSnapshot) (int, error) {
	files, err := findGeminiSessionFiles(tmpDir)
	if err != nil {
		return 0, err
	}
	if len(files) == 0 {
		return 0, nil
	}

	sessionIDs := make(map[string]bool)
	sessionCount := 0
	quotaLimitEvents := 0

	for _, path := range files {
		chat, err := readGeminiChatFile(path)
		if err != nil {
			continue
		}

		sessionID := strings.TrimSpace(chat.SessionID)
		if sessionID == "" {
			sessionID = path
		}
		if sessionIDs[sessionID] {
			continue
		}
		sessionIDs[sessionID] = true
		sessionCount++

		for _, msg := range chat.Messages {
			if isQuotaLimitMessage(msg.Content) {
				quotaLimitEvents++
			}
		}
	}

	if sessionCount == 0 {
		return 0, nil
	}

	if quotaLimitEvents > 0 {
		snap.Raw["quota_limit_detected"] = "true"
		if _, hasQuota := snap.Metrics["quota"]; !hasQuota {
			limit := 100.0
			remaining := 0.0
			used := 100.0
			snap.Metrics["quota"] = core.Metric{
				Limit:     &limit,
				Remaining: &remaining,
				Used:      &used,
				Unit:      "%",
				Window:    "daily",
			}
			applyQuotaStatus(snap, 0)
		}
	}

	return sessionCount, nil
}
