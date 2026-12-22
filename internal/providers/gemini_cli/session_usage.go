package gemini_cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

// readLocalQuotaLimitFallback counts the readable session transcripts and
// marks the quota as used up when one of them shows the limit message.
func (p *Provider) readLocalQuotaLimitFallback(tmpDir string, snap *core.UsageSnapshot) (int, error) {
	files, err := findGeminiSessionFiles(tmpDir)
	if err != nil {
		return 0, err
	}
	sessions, limitHit := 0, false
	for _, path := range files {
		messages, err := readGeminiChat(path)
		if err != nil {
			continue
		}
		sessions++
		limitHit = limitHit || slices.ContainsFunc(messages, func(m geminiChatMessage) bool { return isQuotaLimitMessage(m.Content) })
	}
	if limitHit {
		snap.Raw["quota_limit_detected"] = "true"
		snap.Metrics["quota"] = shared.Percent(0, "daily")
		applyQuotaStatus(snap, 0)
	}
	return sessions, nil
}

func isQuotaLimitMessage(content json.RawMessage) bool {
	text := string(content)
	var parts []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &parts) == nil {
		joined := ""
		for _, part := range parts {
			joined += part.Text + " "
		}
		// A list without any text (tool calls) is searched as it stands.
		if strings.TrimSpace(joined) != "" {
			text = joined
		}
	}
	return shared.ContainsAny(strings.ToLower(text), "usage limit reached", "all pro models", "/stats for usage details")
}

// findGeminiSessionFiles scans the Gemini CLI tmp dir for session transcripts,
// accommodating both the legacy and modern on-disk layouts:
//
//   - legacy:   `<tmpDir>/<uuid>/session-*.json`
//   - modern:   `<tmpDir>/<uuid>/chats/<name>.json` and `<name>.jsonl`
//
// `backup` directories shadow the active transcripts and are skipped.
func findGeminiSessionFiles(tmpDir string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(tmpDir, func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && strings.EqualFold(d.Name(), "backup"):
			return filepath.SkipDir
		case !d.IsDir() && isGeminiSessionFile(strings.ToLower(filepath.ToSlash(path))):
			files = append(files, path)
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("walk gemini tmp dir: %w", err)
	}
	return files, nil
}

func isGeminiSessionFile(slashPath string) bool {
	ext := filepath.Ext(slashPath)
	return ext == ".json" && strings.HasPrefix(path.Base(slashPath), "session-") ||
		(ext == ".json" || ext == ".jsonl") && strings.Contains(slashPath, "/chats/")
}

// readGeminiChat returns a transcript's messages. A .jsonl file holds one
// JSON object per line, where lines without a type are session headers.
func readGeminiChat(path string) ([]geminiChatMessage, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(filepath.Ext(path), ".jsonl") {
		var chat struct {
			Messages []geminiChatMessage `json:"messages"`
		}
		err := json.Unmarshal(data, &chat)
		return chat.Messages, err
	}
	var messages []geminiChatMessage
	for line := range bytes.Lines(data) {
		var msg geminiChatMessage
		if json.Unmarshal(line, &msg) == nil && msg.Type != "" {
			messages = append(messages, msg)
		}
	}
	return messages, nil
}
