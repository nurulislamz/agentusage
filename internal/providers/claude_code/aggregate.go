package claude_code

import (
	"path/filepath"
	"time"
)

// CostMode selects how a per-message cost is derived when aggregating
// conversation logs.
type CostMode string

const (
	// CostModeCalculate always recomputes cost from tokens at current model
	// rates. This is agentUsage's historical behaviour and the default.
	CostModeCalculate CostMode = "calculate"
	// CostModeDisplay trusts the costUSD recorded in the JSONL entry and shows
	// 0 when it is absent.
	CostModeDisplay CostMode = "display"
	// CostModeAuto uses the recorded costUSD when present and otherwise
	// recomputes from tokens.
	CostModeAuto CostMode = "auto"
)

// UsageStat is a single deduplicated assistant turn extracted from the Claude
// Code conversation logs, with its cost already resolved. It is the unit the
// headless report subcommands and the statusline aggregate over.
type UsageStat struct {
	Time        time.Time
	Model       string // raw model id as recorded in the JSONL
	Project     string // sanitized project/workspace label
	Session     string // session id
	SourcePath  string // originating JSONL file
	Input       int
	Output      int
	CacheRead   int
	CacheCreate int
	Reasoning   int
	Cost        float64
}

// AggregateOptions configures AggregateConversations.
type AggregateOptions struct {
	// ProjectsDir / AltProjectsDir override the conversation roots. When both
	// are empty the Claude Code defaults are used.
	ProjectsDir    string
	AltProjectsDir string
	// TranscriptPath, when set, restricts aggregation to a single JSONL file
	// (used by the statusline for the active session).
	TranscriptPath string
	// Mode selects the cost derivation strategy.
	Mode CostMode
	// Offline skips the network pricing lookup and uses the embedded
	// Anthropic family rates so the call returns instantly.
	Offline bool
}

// conversationProjectLabel derives a stable, sanitized project label from the
// recorded working directory, falling back to the JSONL file's parent dir.
func conversationProjectLabel(cwd, sourcePath string) string {
	if cwd != "" {
		base := filepath.Base(cwd)
		if base != "" && base != "." && base != string(filepath.Separator) {
			return sanitizeModelName(base)
		}
		return sanitizeModelName(cwd)
	}
	dir := filepath.Base(filepath.Dir(sourcePath))
	if dir == "" || dir == "." {
		return "unknown"
	}
	return sanitizeModelName(dir)
}
