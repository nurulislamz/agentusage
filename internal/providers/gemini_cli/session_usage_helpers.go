package gemini_cli

import (
	"bytes"
	"encoding/json"
	"strings"
)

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
