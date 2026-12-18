package cursor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"
)

type statusLinePayload struct {
	SessionID        string                     `json:"session_id"`
	SessionName      string                     `json:"session_name,omitempty"`
	TranscriptPath   string                     `json:"transcript_path,omitempty"`
	RenderWidthChars int                        `json:"render_width_chars,omitempty"`
	CWD              string                     `json:"cwd"`
	Autorun          bool                       `json:"autorun,omitempty"`
	Model            statusLineModel            `json:"model"`
	Workspace        statusLineWorkspace        `json:"workspace"`
	Version          string                     `json:"version"`
	OutputStyle      statusLineOutputStyle      `json:"output_style,omitempty"`
	ContextWindow    statusLineContextWindow    `json:"context_window"`
	Vim              *statusLineVim             `json:"vim,omitempty"`
	Worktree         *statusLineWorktree        `json:"worktree,omitempty"`
	Quota            map[string]statusLineQuota `json:"quota,omitempty"`
	AgentState       string                     `json:"agent_state,omitempty"`
	PlanTier         string                     `json:"plan_tier,omitempty"`
	Email            string                     `json:"email,omitempty"`
	AuthInfo         *statusLineAuthInfo        `json:"auth_info,omitempty"`
	ReceivedAt       time.Time                  `json:"received_at"`
}

type statusLineModel struct {
	ID           string `json:"id"`
	DisplayName  string `json:"display_name"`
	ParamSummary string `json:"param_summary,omitempty"`
	MaxMode      bool   `json:"max_mode,omitempty"`
	Effort       string `json:"effort,omitempty"`
	Fast         bool   `json:"fast,omitempty"`
}

type statusLineWorkspace struct {
	CurrentDir string   `json:"current_dir"`
	ProjectDir string   `json:"project_dir"`
	AddedDirs  []string `json:"added_dirs,omitempty"`
}

type statusLineContextWindow struct {
	TotalInputTokens    int64                   `json:"total_input_tokens"`
	TotalOutputTokens   *int64                  `json:"total_output_tokens,omitempty"`
	ContextWindowSize   *int64                  `json:"context_window_size,omitempty"`
	UsedPercentage      *float64                `json:"used_percentage,omitempty"`
	RemainingPercentage *float64                `json:"remaining_percentage,omitempty"`
	CurrentUsage        *statusLineCurrentUsage `json:"current_usage,omitempty"`
}

type statusLineCurrentUsage struct {
	InputTokens         int64 `json:"input_tokens"`
	OutputTokens        int64 `json:"output_tokens"`
	CacheReadTokens     int64 `json:"cache_read_input_tokens"`
	CacheWriteTokens    int64 `json:"cache_creation_input_tokens"`
	AlternateCacheWrite int64 `json:"cache_write_tokens"`
}

func (u *statusLineCurrentUsage) CacheWriteTokensValue() int64 {
	if u == nil {
		return 0
	}
	if u.CacheWriteTokens > 0 {
		return u.CacheWriteTokens
	}
	return u.AlternateCacheWrite
}

func (u *statusLineCurrentUsage) TotalTokens() int64 {
	if u == nil {
		return 0
	}
	return u.InputTokens + u.OutputTokens + u.CacheReadTokens + u.CacheWriteTokensValue()
}

type statusLineQuota struct {
	RemainingFraction *float64 `json:"remaining_fraction"`
	ResetTime         string   `json:"reset_time,omitempty"`
	ResetInSeconds    *int64   `json:"reset_in_seconds,omitempty"`
	Disabled          bool     `json:"disabled,omitempty"`
}

// UnmarshalJSON accepts the documented object form and numeric fraction forms.
func (q *statusLineQuota) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("null")) || len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] == '{' {
		type quotaAlias statusLineQuota
		var decoded quotaAlias
		if err := json.Unmarshal(trimmed, &decoded); err != nil {
			return err
		}
		*q = statusLineQuota(decoded)
		return nil
	}
	var fraction float64
	if err := json.Unmarshal(trimmed, &fraction); err != nil {
		return err
	}
	q.RemainingFraction = &fraction
	return nil
}

type statusLineVim struct {
	Mode string `json:"mode"`
}

type statusLineWorktree struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type statusLineAuthInfo struct {
	Email       string `json:"email"`
	DisplayName string `json:"displayName"`
	UserID      any    `json:"userId"`
	AuthID      string `json:"authId"`
}

type statusLineOutputStyle struct {
	Name string `json:"name"`
}

func parseStatusLinePayload(data []byte) (statusLinePayload, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return statusLinePayload{}, fmt.Errorf("empty status-line payload")
	}
	var payload statusLinePayload
	if err := json.Unmarshal(data, &payload); err != nil {
		return statusLinePayload{}, fmt.Errorf("parse status-line JSON: %w", err)
	}
	if payload.Quota == nil {
		payload.Quota = make(map[string]statusLineQuota)
	}
	return payload, nil
}
