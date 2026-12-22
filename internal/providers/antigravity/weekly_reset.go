package antigravity

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

// fetchAvailableModels reports only each model's binding limit, so while the
// Gemini 5h window binds the weekly reset time is not returned at all. We
// remember the last weekly reset seen for each account and reuse it while it
// is still in the future.

type weeklyResetCache struct {
	GeminiWeeklyReset time.Time `json:"gemini_weekly_reset"`
}

func weeklyResetCachePath(acctID string) string {
	stateDir, err := config.DefaultStateDir()
	if err != nil || strings.TrimSpace(stateDir) == "" || strings.TrimSpace(acctID) == "" {
		return ""
	}
	name := strings.NewReplacer("/", "_", "\\", "_").Replace(acctID)
	return filepath.Join(stateDir, fmt.Sprintf("%s-weekly-reset.json", name))
}

func loadWeeklyResetCache(path string) (weeklyResetCache, bool) {
	if path == "" {
		return weeklyResetCache{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return weeklyResetCache{}, false
	}
	var c weeklyResetCache
	if json.Unmarshal(data, &c) != nil || c.GeminiWeeklyReset.IsZero() {
		return weeklyResetCache{}, false
	}
	return c, true
}

func saveWeeklyResetCache(path string, c weeklyResetCache) {
	if path == "" {
		return
	}
	data, err := json.Marshal(c)
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	tmp := path + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		_ = os.Rename(tmp, path)
	}
}

// applyWeeklyResetMemory stores a reported Gemini weekly reset, or fills a
// missing one from the last reported value when it has not yet passed.
func applyWeeklyResetMemory(snap *core.UsageSnapshot, path string, now time.Time) {
	if snap == nil || path == "" {
		return
	}
	if _, ok := snap.Metrics["quota_gemini_weekly"]; !ok {
		return
	}
	if reset, ok := snap.Resets["quota_gemini_weekly"]; ok && !reset.IsZero() {
		saveWeeklyResetCache(path, weeklyResetCache{GeminiWeeklyReset: reset.UTC()})
		return
	}
	cached, ok := loadWeeklyResetCache(path)
	if !ok || !cached.GeminiWeeklyReset.After(now) {
		snap.SetDiagnostic("gemini_weekly_reset", "unknown: Google reports it only while the weekly limit binds")
		return
	}
	snap.Resets["quota_gemini_weekly"] = cached.GeminiWeeklyReset
	snap.Resets["quota_gemini_weekly_reset"] = cached.GeminiWeeklyReset
	snap.SetDiagnostic("gemini_weekly_reset", "last reported by Google")
}
