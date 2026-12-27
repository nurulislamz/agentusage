package codex

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

func (p *Provider) readLatestSession(sessionsDir string, snap *core.UsageSnapshot) error {
	latest, err := findLatestSessionFile(sessionsDir)
	if err != nil {
		return fmt.Errorf("finding latest session: %w", err)
	}

	payload, err := findLastTokenCount(latest)
	if err != nil {
		return fmt.Errorf("reading session: %w", err)
	}
	if payload == nil {
		return errors.New("no token_count events in latest session")
	}
	limits := payload.RateLimits
	if limits == nil {
		return nil
	}
	applyUsageLimitDetails(&limits.usageLimitDetails, "rate_limit", snap)
	applyCreditLimitDetails(cmp.Or(limits.IndividualLimitV2, limits.IndividualLimit), snap)
	snap.SetAttribute("plan_type", limits.PlanType)
	return nil
}

func findLatestSessionFile(sessionsDir string) (latest string, err error) {
	var modTime time.Time
	err = filepath.WalkDir(sessionsDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.EqualFold(filepath.Ext(path), ".jsonl") {
			return err
		}
		info, err := d.Info()
		if err == nil && (latest == "" || info.ModTime().After(modTime)) {
			latest, modTime = path, info.ModTime()
		}
		return err
	})
	if latest == "" && (err == nil || os.IsNotExist(err)) {
		err = fmt.Errorf("no session files found in %s", sessionsDir)
	}
	return latest, err
}

// findLastTokenCount reads the file backwards in growing chunks, since the
// latest event is near the end and session logs can be very large. It returns
// nil when there is no such event.
func findLastTokenCount(path string) (*eventPayload, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	for tail := int64(512 * 1024); ; tail *= 2 {
		tail = min(tail, info.Size())
		data := make([]byte, tail)
		if _, err := f.ReadAt(data, info.Size()-tail); err != nil && err != io.EOF {
			return nil, err
		}
		lines := bytes.Split(data, []byte("\n"))
		if tail < info.Size() {
			lines = lines[1:] // cut off mid-record
		}
		for _, line := range slices.Backward(lines) {
			var event struct {
				Type    string       `json:"type"`
				Payload eventPayload `json:"payload"`
			}
			if bytes.Contains(line, []byte(`"token_count"`)) && json.Unmarshal(line, &event) == nil &&
				event.Type == "event_msg" && event.Payload.Type == "token_count" {
				return &event.Payload, nil
			}
		}
		if tail == info.Size() {
			return nil, nil
		}
	}
}

func formatWindow(minutes int) string {
	hours, rest := minutes/60, minutes%60
	switch {
	case minutes <= 0:
		return ""
	case hours == 0:
		return fmt.Sprintf("%dm", minutes)
	case rest != 0:
		return fmt.Sprintf("%dh%dm", hours, rest)
	case hours < 24:
		return fmt.Sprintf("%dh", hours)
	case hours%24 == 0:
		return fmt.Sprintf("%dd", hours/24)
	}
	return fmt.Sprintf("%dd%dh", hours/24, hours%24)
}

type eventPayload struct {
	Type       string `json:"type"`
	RateLimits *struct {
		usageLimitDetails
		IndividualLimit   *creditLimitDetails `json:"individual_limit"`
		IndividualLimitV2 *creditLimitDetails `json:"individualLimit"`
		PlanType          string              `json:"plan_type"`
	} `json:"rate_limits"`
}
