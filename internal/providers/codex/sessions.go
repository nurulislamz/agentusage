package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

func (p *Provider) readLatestSession(sessionsDir string, snap *core.UsageSnapshot) error {
	latestFile, err := findLatestSessionFile(sessionsDir)
	if err != nil {
		return fmt.Errorf("finding latest session: %w", err)
	}

	snap.Raw["latest_session_file"] = filepath.Base(latestFile)
	if fi, statErr := os.Stat(latestFile); statErr == nil {
		snap.SetAttribute("last_active_at", fi.ModTime().Format(time.RFC3339))
	}

	lastPayload, err := findLastTokenCount(latestFile)
	if err != nil {
		return fmt.Errorf("reading session: %w", err)
	}

	if lastPayload == nil {
		return fmt.Errorf("no token_count events in latest session")
	}

	if lastPayload.RateLimits != nil {
		rl := lastPayload.RateLimits
		rateLimitSet := false

		if rl.Primary != nil {
			limit := float64(100)
			used := rl.Primary.UsedPercent
			remaining := 100 - used
			windowStr := formatWindow(rl.Primary.WindowMinutes)
			snap.Metrics["rate_limit_primary"] = core.Metric{Limit: &limit, Used: &used, Remaining: &remaining, Unit: "%", Window: windowStr}

			if rl.Primary.ResetsAt > 0 {
				snap.Resets["rate_limit_primary"] = time.Unix(rl.Primary.ResetsAt, 0)
			}
			rateLimitSet = true
		}

		if rl.Secondary != nil {
			limit := float64(100)
			used := rl.Secondary.UsedPercent
			remaining := 100 - used
			windowStr := formatWindow(rl.Secondary.WindowMinutes)
			snap.Metrics["rate_limit_secondary"] = core.Metric{Limit: &limit, Used: &used, Remaining: &remaining, Unit: "%", Window: windowStr}

			if rl.Secondary.ResetsAt > 0 {
				snap.Resets["rate_limit_secondary"] = time.Unix(rl.Secondary.ResetsAt, 0)
			}
			rateLimitSet = true
		}

		if rl.Credits != nil {
			if rl.Credits.Unlimited {
				snap.Raw["credits"] = "unlimited"
			} else if rl.Credits.HasCredits {
				snap.Raw["credits"] = "available"
				if rl.Credits.Balance != nil {
					snap.Raw["credit_balance"] = fmt.Sprintf("$%.2f", *rl.Credits.Balance)
				}
			} else {
				snap.Raw["credits"] = "none"
			}
		}
		applyCreditLimitDetails(firstCreditLimit(rl.IndividualLimitV2, rl.IndividualLimit), snap, "session")

		if rl.PlanType != nil {
			snap.Raw["plan_type"] = *rl.PlanType
		}
		if rateLimitSet && snap.Raw["rate_limit_source"] == "" {
			snap.Raw["rate_limit_source"] = "session"
		}
	}

	return nil
}

func findLatestSessionFile(sessionsDir string) (string, error) {
	fileInfos, err := collectFilesWithStat([]string{sessionsDir}, map[string]bool{".jsonl": true})
	if err != nil {
		return "", fmt.Errorf("collect codex latest session files: %w", err)
	}
	files := make([]string, 0, len(fileInfos))
	for path := range fileInfos {
		files = append(files, path)
	}

	if len(files) == 0 {
		return "", fmt.Errorf("no session files found in %s", sessionsDir)
	}

	sort.Slice(files, func(i, j int) bool {
		si := fileInfos[files[i]]
		sj := fileInfos[files[j]]
		if si == nil || sj == nil {
			return false
		}
		return si.ModTime().After(sj.ModTime())
	})

	return files[0], nil
}

func findLastTokenCount(path string) (*eventPayload, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	size := info.Size()
	for tailBytes := int64(512 * 1024); ; tailBytes *= 2 {
		if tailBytes > size {
			tailBytes = size
		}
		tailOffset := size - tailBytes
		if tailOffset > 0 {
			f, err := os.Open(path)
			if err != nil {
				return nil, err
			}
			if _, err := f.Seek(tailOffset, io.SeekStart); err != nil {
				_ = f.Close()
				return nil, err
			}
			reader := bufio.NewReaderSize(f, 64*1024)
			discarded, err := reader.ReadBytes('\n')
			_ = f.Close()
			if err != nil && err != io.EOF {
				return nil, err
			}
			tailOffset += int64(len(discarded))
		}

		var lastPayload *eventPayload
		_, _, err := walkSessionFileFrom(path, tailOffset, 0, func(record sessionLine) error {
			if record.EventPayload == nil || record.EventPayload.Type != "token_count" {
				return nil
			}
			payload := *record.EventPayload
			lastPayload = &payload
			return nil
		})
		if err != nil {
			return nil, err
		}
		if lastPayload != nil || tailOffset == 0 {
			return lastPayload, nil
		}
		if tailBytes == size {
			return nil, nil
		}
	}
}

func collectFilesWithStat(roots []string, exts map[string]bool) (map[string]os.FileInfo, error) {
	result := make(map[string]os.FileInfo)
	for _, root := range roots {
		root = expandHome(root)
		if root == "" {
			continue
		}
		info, err := os.Stat(root)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("stat %s: %w", root, err)
		}
		if info == nil {
			continue
		}
		if !info.IsDir() {
			ext := strings.ToLower(filepath.Ext(root))
			if exts[ext] {
				result[root] = info
			}
			continue
		}
		if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d == nil || d.IsDir() {
				return nil
			}
			ext := strings.ToLower(filepath.Ext(path))
			if !exts[ext] {
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				return err
			}
			if fi != nil {
				result[path] = fi
			}
			return nil
		}); err != nil {
			return nil, fmt.Errorf("walk %s: %w", root, err)
		}
	}
	return result, nil
}

func expandHome(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if strings.HasPrefix(path, "~/") || path == "~" {
		home, err := os.UserHomeDir()
		if err == nil && home != "" {
			if path == "~" {
				return home
			}
			return filepath.Join(home, path[2:])
		}
	}
	return path
}

func formatWindow(minutes int) string {
	if minutes <= 0 {
		return ""
	}
	if minutes < 60 {
		return fmt.Sprintf("%dm", minutes)
	}
	hours := minutes / 60
	remaining := minutes % 60
	if remaining == 0 {
		if hours >= 24 {
			days := hours / 24
			leftover := hours % 24
			if leftover == 0 {
				return fmt.Sprintf("%dd", days)
			}
			return fmt.Sprintf("%dd%dh", days, leftover)
		}
		return fmt.Sprintf("%dh", hours)
	}
	return fmt.Sprintf("%dh%dm", hours, remaining)
}

type sessionEvent struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type eventPayload struct {
	Type       string      `json:"type"`
	RateLimits *rateLimits `json:"rate_limits,omitempty"`
}

type sessionLine struct {
	Timestamp    string
	LineNumber   int
	EventPayload *eventPayload
}

// walkSessionFileFrom walks complete JSONL records starting at byteOffset.
func walkSessionFileFrom(path string, byteOffset int64, startLine int, fn func(sessionLine) error) (int64, int, error) {
	return walkSessionFileRange(path, byteOffset, -1, startLine, fn)
}

// walkSessionFileRange is the bounded form used when a caller must parse a
// filesystem snapshot without consuming bytes appended after it was taken.
// A negative endOffset reads through the current EOF.
func walkSessionFileRange(path string, byteOffset int64, endOffset int64, startLine int, fn func(sessionLine) error) (int64, int, error) {
	f, err := os.Open(path)
	if err != nil {
		return byteOffset, startLine, err
	}
	defer f.Close()

	if _, err := f.Seek(byteOffset, io.SeekStart); err != nil {
		return byteOffset, startLine, err
	}

	var source io.Reader = f
	if endOffset >= 0 {
		if endOffset < byteOffset {
			return byteOffset, startLine, fmt.Errorf("codex session end offset %d precedes start offset %d", endOffset, byteOffset)
		}
		source = io.LimitReader(f, endOffset-byteOffset)
	}
	reader := bufio.NewReaderSize(source, 512*1024)
	nextOffset := byteOffset
	lineNumber := startLine
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > maxScannerBufferSize {
			nextOffset += int64(len(line))
			lineNumber++
			if readErr == io.EOF {
				return nextOffset, lineNumber, nil
			}
			if readErr != nil {
				return nextOffset, lineNumber, readErr
			}
			continue
		}
		if len(line) == 0 && readErr == io.EOF {
			return nextOffset, lineNumber, nil
		}

		// Do not consume a partially-written final record.
		if readErr == io.EOF && !json.Valid(bytes.TrimSpace(line)) {
			return nextOffset, lineNumber, nil
		}

		lineNumber++
		nextOffset += int64(len(line))
		if record, ok := decodeSessionLine(line, lineNumber); ok {
			if err := fn(record); err != nil {
				return nextOffset, lineNumber, err
			}
		}

		if readErr == io.EOF {
			return nextOffset, lineNumber, nil
		}
		if readErr != nil {
			return nextOffset, lineNumber, readErr
		}
	}
}

func decodeSessionLine(line []byte, lineNumber int) (sessionLine, bool) {
	if !bytes.Contains(line, []byte(`"type":"event_msg"`)) {
		return sessionLine{}, false
	}

	var event sessionEvent
	if err := json.Unmarshal(line, &event); err != nil {
		return sessionLine{}, false
	}
	if event.Type != "event_msg" {
		return sessionLine{}, false
	}

	var payload eventPayload
	if json.Unmarshal(event.Payload, &payload) != nil {
		return sessionLine{}, false
	}
	return sessionLine{
		Timestamp:    event.Timestamp,
		LineNumber:   lineNumber,
		EventPayload: &payload,
	}, true
}
