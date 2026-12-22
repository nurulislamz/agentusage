package cursor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

const (
	providerID           = "cursor"
	defaultAccountID     = "cursor"
	quotaNearLimitRatio  = 0.15
	statusFilePathEnvVar = "AGENTUSAGE_CURSOR_STATUS_FILE"
)

// Provider exposes Cursor usage from the local status line plus DashboardService plan buckets.
type Provider struct {
	shared.Base
	clock core.Clock
}

// New returns the Cursor provider.
func New() *Provider {
	return &Provider{
		Base: shared.NewBase(core.ProviderSpec{
			ID: providerID,
			Info: core.ProviderInfo{
				Name:         "Cursor IDE",
				Capabilities: []string{"local_config", "statusline", "token_usage", "quota", "by_model", "by_workspace"},
				DocURL:       "https://www.cursor.com/",
			},
			Auth: core.ProviderAuthSpec{
				Type:             core.ProviderAuthTypeLocal,
				DefaultAccountID: defaultAccountID,
			},
			Setup: core.ProviderSetupSpec{
				DocsURL: "https://www.cursor.com/",
				Quickstart: []string{
					"Install and run Cursor CLI so ~/.cursor exists.",
					"Sign in with `agent login` so agentusage can read your plan usage.",
				},
			},
			Dashboard: shared.Dashboard([]string{
				"plan_percent_used",
				"plan_auto_percent_used",
				"plan_api_percent_used",
				"quota",
				"team_budget",
			}, map[string]string{
				"context_window":         "Context Window",
				"quota":                  "Cursor Quota",
				"total_input_tokens":     "Session Input",
				"plan_percent_used":      "Included",
				"plan_auto_percent_used": "Auto",
				"plan_api_percent_used":  "API",
			}),
		}),
		clock: core.SystemClock{},
	}
}

// DefaultStatusFilePath returns the path written by the installed Cursor status-line command.
func DefaultStatusFilePath() string {
	if path := strings.TrimSpace(os.Getenv(statusFilePathEnvVar)); path != "" {
		return path
	}
	stateDir, err := config.DefaultStateDir()
	if err != nil || strings.TrimSpace(stateDir) == "" {
		return ""
	}
	return filepath.Join(stateDir, "cursor-status.json")
}

func statusFilePath(acct core.AccountConfig) string {
	return strings.TrimSpace(acct.Path("status_file", DefaultStatusFilePath()))
}

// Fetch projects the latest captured status-line document into a snapshot.
func (p *Provider) Fetch(ctx context.Context, acct core.AccountConfig) (core.UsageSnapshot, error) {
	snap := core.NewUsageSnapshot(p.ID(), acct.ID)
	path := statusFilePath(acct)
	if path != "" {
		snap.Raw["status_file"] = path
	}

	if err := ctx.Err(); err != nil {
		return snap, err
	}
	if path == "" {
		p.applyLivePlanUsage(ctx, acct, &snap)
		if _, ok := snap.Metrics["plan_percent_used"]; ok {
			return snap, nil
		}
		snap.Status = core.StatusAuth
		snap.Message = "Cursor status-line path is unavailable"
		return snap, nil
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			// Check if container/account has a cli-config.json
			configDir := strings.TrimSpace(acct.Path("config_dir", ""))
			if configDir == "" {
				if home, hErr := os.UserHomeDir(); hErr == nil {
					boxName := strings.TrimPrefix(acct.ID, "cursor-")
					if boxName != acct.ID && boxName != "" {
						for _, cDir := range []string{".agent-containers", ".cursor-containers"} {
							candidate := filepath.Join(home, cDir, boxName, ".cursor")
							if fileExists(filepath.Join(candidate, "cli-config.json")) {
								configDir = candidate
								break
							}
						}
					}
					if configDir == "" && path == DefaultStatusFilePath() {
						configDir = filepath.Join(home, ".cursor")
					}
				}
			}

			if configDir != "" {
				cfgFile := filepath.Join(configDir, "cli-config.json")
				if cfgData, cErr := os.ReadFile(cfgFile); cErr == nil {
					var cfg struct {
						Model struct {
							DisplayName string `json:"displayName"`
							ModelID     string `json:"modelId"`
						} `json:"model"`
						AuthInfo struct {
							Email       string `json:"email"`
							DisplayName string `json:"displayName"`
							AuthID      string `json:"authId"`
						} `json:"authInfo"`
					}
					if json.Unmarshal(cfgData, &cfg) == nil && (cfg.AuthInfo.Email != "" || cfg.AuthInfo.AuthID != "") {
						snap.Status = core.StatusOK
						snap.Timestamp = time.Now().UTC()
						if cfg.AuthInfo.Email != "" {
							snap.SetAttribute("email", cfg.AuthInfo.Email)
							snap.SetAttribute("account_email", cfg.AuthInfo.Email)
						}
						if cfg.AuthInfo.DisplayName != "" {
							snap.SetAttribute("username", cfg.AuthInfo.DisplayName)
						}
						mName := cfg.Model.DisplayName
						if mName == "" {
							mName = cfg.Model.ModelID
						}
						if mName != "" {
							snap.SetAttribute("model", mName)
						}
						p.applyLivePlanUsage(ctx, acct, &snap)
						return snap, nil
					}
				}
			}

			snap.Status = core.StatusAuth
			snap.Message = "Not signed in to Cursor"
			snap.SetDiagnostic("setup", "Run `"+loginCommand(acct)+"`")
			p.applyLivePlanUsage(ctx, acct, &snap)
			if _, ok := snap.Metrics["plan_percent_used"]; ok {
				snap.Status = core.StatusOK
				snap.Message = ""
			}
			return snap, nil
		}
		return snap, fmt.Errorf("cursor: read status file: %w", err)
	}

	payload, err := parseStatusLinePayload(data)
	if err != nil {
		snap.Status = core.StatusError
		snap.Message = "Cursor status-line data is malformed"
		snap.SetDiagnostic("parse_error", err.Error())
		return snap, nil
	}

	projectSnapshot(&snap, payload)
	p.applyLivePlanUsage(ctx, acct, &snap)
	return snap, nil
}

func (p *Provider) applyLivePlanUsage(ctx context.Context, acct core.AccountConfig, snap *core.UsageSnapshot) {
	if p == nil || snap == nil {
		return
	}
	if err := ctx.Err(); err != nil {
		return
	}
	token, auth := resolveCursorAccessToken(acct)
	if token == "" {
		return
	}
	live, err := NewClient(acct.BaseURL, nil).fetchLivePlanUsage(ctx, token)
	if err != nil {
		snap.SetDiagnostic("plan_api_error", err.Error())
		if errors.Is(err, errSessionExpired) && snap.Status != core.StatusError {
			snap.Status = core.StatusAuth
			snap.Message = "Cursor session expired: run `" + loginCommand(acct) + "`"
		}
		return
	}
	applyLivePlanToSnapshot(snap, live, auth)
}

func loginCommand(acct core.AccountConfig) string {
	return strings.Join(LoginArgs(acct), " ")
}

// LoginArgs is the command that signs an account in: `agent login` for the
// default Cursor profile, `agent-box <box> login` for a cursor-<box> account.
func LoginArgs(acct core.AccountConfig) []string {
	box := strings.TrimPrefix(acct.ID, "cursor-")
	if box == acct.ID || box == "" {
		return []string{"agent", "login"}
	}
	return []string{"agent-box", box, "login"}
}

func applyLivePlanToSnapshot(snap *core.UsageSnapshot, live livePlanUsage, auth LocalAuthInfo) {
	if snap == nil {
		return
	}
	snap.EnsureMaps()
	snap.Timestamp = time.Now().UTC()
	setPct := func(key string, used *float64) {
		if used == nil {
			return
		}
		pct := min(max(*used, 0), 100)
		metric := core.Metric{
			Limit:     core.Float64Ptr(100),
			Used:      core.Float64Ptr(pct),
			Remaining: core.Float64Ptr(100 - pct),
			Unit:      "%",
			Window:    "monthly",
		}
		snap.Metrics[key] = metric
		if !live.ResetAt.IsZero() {
			snap.Resets[key] = live.ResetAt
			snap.Resets[key+"_reset"] = live.ResetAt
		}
	}
	setPct("plan_percent_used", live.Included)
	setPct("plan_auto_percent_used", live.Auto)
	setPct("plan_api_percent_used", live.API)
	if m, ok := snap.Metrics["plan_percent_used"]; ok {
		snap.Metrics["cursor_plan_usage"] = m
		if !live.ResetAt.IsZero() {
			snap.Resets["cursor_plan_usage"] = live.ResetAt
			snap.Resets["quota"] = live.ResetAt
			snap.Resets["billing_cycle_end"] = live.ResetAt
		}
	}
	if planBucketHitMonthlyLimit(live) && snap.Status != core.StatusError {
		snap.Status = core.StatusLimited
		snap.Message = "Monthly usage has been hit"
	}
	if live.PlanName != "" {
		snap.SetAttribute("plan_tier", live.PlanName)
	} else if auth.MembershipType != "" {
		snap.SetAttribute("plan_tier", auth.MembershipType)
	}
	if live.Ondemand != "" {
		snap.SetAttribute("ondemand", live.Ondemand)
	}
	if auth.Email != "" && snap.Attributes["account_email"] == "" {
		snap.SetAttribute("account_email", auth.Email)
		snap.Raw["account_email"] = auth.Email
	}
	snap.Raw["plan_source"] = "dashboard_api"
	if snap.Status == "" || snap.Status == core.StatusAuth {
		snap.Status = core.StatusOK
	}
}

func planBucketHitMonthlyLimit(live livePlanUsage) bool {
	hit := func(v *float64) bool {
		return v != nil && *v >= 100
	}
	return hit(live.Auto) || hit(live.API)
}

// HasChanged reports whether the Cursor status-line state file has been modified since the given time.
func (p *Provider) HasChanged(acct core.AccountConfig, since time.Time) (bool, error) {
	path := statusFilePath(acct)
	if path == "" {
		return false, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return info.ModTime().After(since), nil
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func projectSnapshot(snap *core.UsageSnapshot, payload statusLinePayload) {
	if snap == nil {
		return
	}

	snap.Timestamp = time.Now().UTC()
	if !payload.ReceivedAt.IsZero() {
		snap.SetAttribute("status_line_received_at", payload.ReceivedAt.UTC().Format(time.RFC3339))
		snap.Raw["status_line_received_at"] = payload.ReceivedAt.UTC().Format(time.RFC3339)
	}
	snap.Status = statusFromQuota(payload)

	modelID := strings.TrimSpace(payload.Model.ID)
	modelName := strings.TrimSpace(payload.Model.DisplayName)
	if modelName == "" {
		modelName = modelID
	}
	if modelID != "" {
		snap.SetAttribute("model_id", modelID)
	}
	if modelName != "" {
		snap.SetAttribute("model", modelName)
	}
	if payload.Model.ParamSummary != "" {
		snap.SetAttribute("model_param", payload.Model.ParamSummary)
	}
	if workspace := statusWorkspace(payload); workspace != "" {
		snap.SetAttribute("workspace", workspace)
	}
	if payload.SessionID != "" {
		snap.SetAttribute("session_id", payload.SessionID)
	}
	if payload.SessionName != "" {
		snap.SetAttribute("session_name", payload.SessionName)
	}
	if payload.Version != "" {
		snap.SetAttribute("cli_version", payload.Version)
	}
	if payload.PlanTier != "" {
		snap.SetAttribute("plan_tier", payload.PlanTier)
	}

	email := payload.Email
	if email == "" && payload.AuthInfo != nil {
		email = payload.AuthInfo.Email
	}
	if email != "" {
		snap.SetAttribute("account_email", email)
		snap.Raw["account_email"] = email
	}
	if payload.Worktree != nil && payload.Worktree.Name != "" {
		snap.SetAttribute("worktree", payload.Worktree.Name)
	}
	if payload.AgentState != "" {
		snap.Raw["agent_state"] = payload.AgentState
	}

	projectQuotaMetrics(snap, payload)

	if q, ok := snap.Metrics["quota"]; ok {
		snap.Metrics["cursor_plan_usage"] = q
		snap.Metrics["plan_percent_used"] = q
	}

	if snap.Message == "" {
		if modelName != "" {
			snap.Message = fmt.Sprintf("Cursor CLI (%s)", modelName)
		} else {
			snap.Message = "Cursor CLI status line"
		}
	}
}

func projectQuotaMetrics(snap *core.UsageSnapshot, payload statusLinePayload) {
	if len(payload.Quota) == 0 {
		return
	}
	keys := slices.Sorted(maps.Keys(payload.Quota))

	now := time.Now().UTC()
	receivedAt := payloadReceivedAt(payload)

	worst := 1.0
	worstName := ""
	found := false
	for _, name := range keys {
		quota := payload.Quota[name]
		if quota.RemainingFraction == nil {
			continue
		}
		remaining := min(max(*quota.RemainingFraction, 0), 1)
		cleanName := shared.SanitizeMetricName(name)

		window := "quota"
		var period time.Duration
		if strings.Contains(cleanName, "5h") {
			window = "5h"
			period = 5 * time.Hour
		} else if strings.Contains(cleanName, "weekly") || strings.Contains(cleanName, "7d") {
			window = "7d"
			period = 7 * 24 * time.Hour
		}

		reset := quotaResetTime(quota, receivedAt)
		if !reset.IsZero() && period > 0 && reset.Before(now) {
			for reset.Before(now) {
				reset = reset.Add(period)
			}
			remaining = 1.0
		}

		remainingPercent := remaining * 100

		metric := core.Metric{
			Limit:     core.Float64Ptr(100),
			Used:      core.Float64Ptr(100 - remainingPercent),
			Remaining: core.Float64Ptr(remainingPercent),
			Unit:      "%",
			Window:    window,
		}

		key := "quota_" + cleanName
		snap.Metrics[key] = metric

		if !reset.IsZero() {
			snap.Resets[key] = reset
			snap.Resets[key+"_reset"] = reset
		}

		if !quota.Disabled {
			if !found || remaining < worst {
				worst = remaining
				worstName = name
				found = true
			}
		}
	}

	if !found {
		return
	}

	remainingPercent := worst * 100
	snap.Metrics["quota"] = core.Metric{
		Limit:     core.Float64Ptr(100),
		Used:      core.Float64Ptr(100 - remainingPercent),
		Remaining: core.Float64Ptr(remainingPercent),
		Unit:      "%",
		Window:    "quota",
	}
	if quota, ok := payload.Quota[worstName]; ok {
		if reset := quotaResetTime(quota, receivedAt); !reset.IsZero() {
			snap.Resets["quota"] = reset
			snap.Resets["quota_reset"] = reset
		}
	}
}

func statusFromQuota(payload statusLinePayload) core.Status {
	// First check context window usage
	if payload.ContextWindow.UsedPercentage != nil {
		used := *payload.ContextWindow.UsedPercentage
		if used >= 100 {
			return core.StatusLimited
		}
		if used >= 85 {
			return core.StatusNearLimit
		}
	}

	worst, ok := worstQuotaFraction(payload)
	if !ok {
		return core.StatusOK
	}
	if worst <= 0 {
		return core.StatusLimited
	}
	if worst < quotaNearLimitRatio {
		return core.StatusNearLimit
	}
	return core.StatusOK
}

func worstQuotaFraction(payload statusLinePayload) (float64, bool) {
	worst := 1.0
	found := false
	for _, quota := range payload.Quota {
		if quota.RemainingFraction == nil || quota.Disabled {
			continue
		}
		fraction := min(max(*quota.RemainingFraction, 0), 1)
		if !found || fraction < worst {
			worst = fraction
			found = true
		}
	}
	return worst, found
}

func statusWorkspace(payload statusLinePayload) string {
	if current := strings.TrimSpace(payload.Workspace.CurrentDir); current != "" {
		return current
	}
	if project := strings.TrimSpace(payload.Workspace.ProjectDir); project != "" {
		return project
	}
	return strings.TrimSpace(payload.CWD)
}

func payloadReceivedAt(payload statusLinePayload) time.Time {
	if !payload.ReceivedAt.IsZero() {
		return payload.ReceivedAt.UTC()
	}
	return time.Now().UTC()
}

func quotaResetTime(quota statusLineQuota, receivedAt time.Time) time.Time {
	if reset := strings.TrimSpace(quota.ResetTime); reset != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, reset); err == nil {
			return parsed.UTC()
		}
	}
	if quota.ResetInSeconds != nil && *quota.ResetInSeconds > 0 {
		return receivedAt.Add(time.Duration(*quota.ResetInSeconds) * time.Second)
	}
	return time.Time{}
}

type statusLinePayload struct {
	SessionID     string                     `json:"session_id"`
	SessionName   string                     `json:"session_name,omitempty"`
	CWD           string                     `json:"cwd"`
	Model         statusLineModel            `json:"model"`
	Workspace     statusLineWorkspace        `json:"workspace"`
	Version       string                     `json:"version"`
	ContextWindow statusLineContextWindow    `json:"context_window"`
	Worktree      *statusLineWorktree        `json:"worktree,omitempty"`
	Quota         map[string]statusLineQuota `json:"quota,omitempty"`
	AgentState    string                     `json:"agent_state,omitempty"`
	PlanTier      string                     `json:"plan_tier,omitempty"`
	Email         string                     `json:"email,omitempty"`
	AuthInfo      *statusLineAuthInfo        `json:"auth_info,omitempty"`
	ReceivedAt    time.Time                  `json:"received_at"`
}

type statusLineModel struct {
	ID           string `json:"id"`
	DisplayName  string `json:"display_name"`
	ParamSummary string `json:"param_summary,omitempty"`
}

type statusLineWorkspace struct {
	CurrentDir string `json:"current_dir"`
	ProjectDir string `json:"project_dir"`
}

type statusLineContextWindow struct {
	UsedPercentage *float64 `json:"used_percentage,omitempty"`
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

type statusLineWorktree struct {
	Name string `json:"name"`
}

type statusLineAuthInfo struct {
	Email string `json:"email"`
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
