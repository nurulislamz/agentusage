package gemini_cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

func formatNamedCountMap(m map[string]int, unit string) string {
	if len(m) == 0 {
		return ""
	}
	parts := make([]string, 0, len(m))
	for name, count := range m {
		if count <= 0 {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s: %d %s", name, count, unit))
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}

func isGeminiToolCallSuccessful(status string) bool {
	status = strings.ToLower(strings.TrimSpace(status))
	return status == "" || status == "success" || status == "succeeded" || status == "ok" || status == "completed"
}

func extractGeminiToolDiffStat(raw json.RawMessage) (geminiDiffStat, bool) {
	var empty geminiDiffStat
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return empty, false
	}

	var root map[string]json.RawMessage
	if json.Unmarshal(raw, &root) != nil {
		return empty, false
	}
	diffRaw, ok := root["diffStat"]
	if !ok {
		return empty, false
	}

	var stat geminiDiffStat
	if json.Unmarshal(diffRaw, &stat) != nil {
		return empty, false
	}

	stat.ModelAddedLines = max(0, stat.ModelAddedLines)
	stat.ModelRemovedLines = max(0, stat.ModelRemovedLines)
	stat.ModelAddedChars = max(0, stat.ModelAddedChars)
	stat.ModelRemovedChars = max(0, stat.ModelRemovedChars)
	stat.UserAddedLines = max(0, stat.UserAddedLines)
	stat.UserRemovedLines = max(0, stat.UserRemovedLines)
	stat.UserAddedChars = max(0, stat.UserAddedChars)
	stat.UserRemovedChars = max(0, stat.UserRemovedChars)

	if stat.ModelAddedLines == 0 &&
		stat.ModelRemovedLines == 0 &&
		stat.ModelAddedChars == 0 &&
		stat.ModelRemovedChars == 0 &&
		stat.UserAddedLines == 0 &&
		stat.UserRemovedLines == 0 &&
		stat.UserAddedChars == 0 &&
		stat.UserRemovedChars == 0 {
		return empty, false
	}

	return stat, true
}

func usageDelta(current, previous tokenUsage) tokenUsage {
	return tokenUsage{
		InputTokens:       current.InputTokens - previous.InputTokens,
		CachedInputTokens: current.CachedInputTokens - previous.CachedInputTokens,
		OutputTokens:      current.OutputTokens - previous.OutputTokens,
		ReasoningTokens:   current.ReasoningTokens - previous.ReasoningTokens,
		ToolTokens:        current.ToolTokens - previous.ToolTokens,
		TotalTokens:       current.TotalTokens - previous.TotalTokens,
	}
}

func validUsageDelta(delta tokenUsage) bool {
	return delta.InputTokens >= 0 &&
		delta.CachedInputTokens >= 0 &&
		delta.OutputTokens >= 0 &&
		delta.ReasoningTokens >= 0 &&
		delta.ToolTokens >= 0 &&
		delta.TotalTokens >= 0
}

func normalizeModelName(name string) string {
	return shared.NormalizeLooseModelName(name)
}

func normalizeClientName(name string) string {
	return shared.NormalizeLooseClientName(name)
}

func sanitizeMetricName(name string) string {
	return shared.SanitizeMetricName(name)
}

func getModelContextLimit(model string) int {
	model = strings.ToLower(model)
	switch {
	case strings.Contains(model, "1.5-pro"), strings.Contains(model, "1.5-flash-8b"):
		return 2_000_000
	case strings.Contains(model, "1.5-flash"):
		return 1_000_000
	case strings.Contains(model, "2.0-flash"):
		return 1_000_000
	case strings.Contains(model, "gemini-3"), strings.Contains(model, "gemini-exp"):
		return 2_000_000
	case strings.Contains(model, "pro"):
		return 32_000
	case strings.Contains(model, "flash"):
		return 32_000
	}
	return 0
}

func dayFromTimestamp(timestamp string) string {
	if timestamp == "" {
		return ""
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
		if parsed, err := time.Parse(layout, timestamp); err == nil {
			return parsed.Format("2006-01-02")
		}
	}
	if len(timestamp) >= 10 {
		candidate := timestamp[:10]
		if _, err := time.Parse("2006-01-02", candidate); err == nil {
			return candidate
		}
	}
	return ""
}

func dayFromSession(startTime, lastUpdated string) string {
	if day := dayFromTimestamp(lastUpdated); day != "" {
		return day
	}
	return dayFromTimestamp(startTime)
}

func isQuotaLimitMessage(content json.RawMessage) bool {
	text := strings.ToLower(parseMessageContentText(content))
	if text == "" {
		return false
	}
	return strings.Contains(text, "usage limit reached") ||
		strings.Contains(text, "all pro models") ||
		strings.Contains(text, "/stats for usage details")
}

func parseMessageContentText(content json.RawMessage) string {
	content = bytes.TrimSpace(content)
	if len(content) == 0 {
		return ""
	}

	var asString string
	if content[0] == '"' && json.Unmarshal(content, &asString) == nil {
		return asString
	}

	var asArray []map[string]any
	if content[0] == '[' && json.Unmarshal(content, &asArray) == nil {
		var parts []string
		for _, item := range asArray {
			if text, ok := item["text"].(string); ok && strings.TrimSpace(text) != "" {
				parts = append(parts, text)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, " ")
		}
	}

	return string(content)
}
