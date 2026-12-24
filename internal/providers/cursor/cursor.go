package cursor

import (
	"cmp"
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
	statusFilePathEnvVar = "AGENTUSAGE_CURSOR_STATUS_FILE"
)

// Provider exposes Cursor usage from the local status line plus DashboardService plan buckets.
type Provider struct {
	shared.Base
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
	shared.SetNonEmpty(snap.Raw, map[string]string{"status_file": path})
	if err := ctx.Err(); err != nil {
		return snap, err
	}
	if path == "" {
		p.applyLivePlanUsage(ctx, acct, &snap)
		if _, ok := snap.Metrics["plan_percent_used"]; !ok {
			snap.Status = core.StatusAuth
			snap.Message = "Cursor status-line path is unavailable"
		}
		return snap, nil
	}

	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		signedIn := applyCLIConfig(&snap, cliConfigDir(acct, path))
		if !signedIn {
			snap.Status = core.StatusAuth
			snap.Message = "Not signed in to Cursor"
			snap.SetDiagnostic("setup", "Run `"+loginCommand(acct)+"`")
		}
		p.applyLivePlanUsage(ctx, acct, &snap)
		if _, ok := snap.Metrics["plan_percent_used"]; ok && !signedIn {
			snap.Status = core.StatusOK
			snap.Message = ""
		}
		return snap, nil
	}
	if err != nil {
		return snap, fmt.Errorf("cursor: read status file: %w", err)
	}

	var payload statusLinePayload
	if err := json.Unmarshal(data, &payload); err != nil {
		snap.Status = core.StatusError
		snap.Message = "Cursor status-line data is malformed"
		snap.SetDiagnostic("parse_error", err.Error())
		return snap, nil
	}
	projectSnapshot(&snap, payload)
	p.applyLivePlanUsage(ctx, acct, &snap)
	return snap, nil
}

// cliConfigDir finds the .cursor directory of an account that has no
// status-line file yet: its configured one, its box's, or the default.
func cliConfigDir(acct core.AccountConfig, statusPath string) string {
	if dir := strings.TrimSpace(acct.Path("config_dir", "")); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	if box, ok := strings.CutPrefix(acct.ID, "cursor-"); ok && box != "" {
		for _, containers := range []string{".agent-containers", ".cursor-containers"} {
			dir := filepath.Join(home, containers, box, ".cursor")
			if info, err := os.Stat(filepath.Join(dir, "cli-config.json")); err == nil && !info.IsDir() {
				return dir
			}
		}
	}
	if statusPath == DefaultStatusFilePath() {
		return filepath.Join(home, ".cursor")
	}
	return ""
}

// applyCLIConfig reads the signed-in identity from cli-config.json and
// reports whether there was one.
func applyCLIConfig(snap *core.UsageSnapshot, configDir string) bool {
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
	if configDir == "" || !shared.ReadJSON(filepath.Join(configDir, "cli-config.json"), &cfg) ||
		(cfg.AuthInfo.Email == "" && cfg.AuthInfo.AuthID == "") {
		return false
	}
	snap.Status = core.StatusOK
	snap.Timestamp = time.Now().UTC()
	snap.SetAttribute("email", cfg.AuthInfo.Email)
	snap.SetAttribute("account_email", cfg.AuthInfo.Email)
	snap.SetAttribute("username", cfg.AuthInfo.DisplayName)
	snap.SetAttribute("model", cmp.Or(cfg.Model.DisplayName, cfg.Model.ModelID))
	return true
}

func (p *Provider) applyLivePlanUsage(ctx context.Context, acct core.AccountConfig, snap *core.UsageSnapshot) {
	token := resolveCursorAccessToken(acct)
	if token == "" || ctx.Err() != nil {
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
	applyLivePlanToSnapshot(snap, live)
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

func applyLivePlanToSnapshot(snap *core.UsageSnapshot, live livePlanUsage) {
	snap.Timestamp = time.Now().UTC()
	for key, used := range map[string]*float64{
		"plan_percent_used":      live.Included,
		"plan_auto_percent_used": live.Auto,
		"plan_api_percent_used":  live.API,
	} {
		if used != nil {
			snap.Metrics[key] = shared.Percent(100-min(max(*used, 0), 100), "monthly")
			shared.SetReset(snap, key, live.ResetAt)
		}
	}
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
	snap.SetAttribute("plan_tier", live.PlanName)
	snap.SetAttribute("ondemand", live.Ondemand)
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

// HasChanged reports whether this account should be fetched again. Signed-in
// accounts always poll: plan usage comes from the Dashboard API and can move
// without the local status-line file changing. Unsigned accounts still watch
// that file.
func (p *Provider) HasChanged(acct core.AccountConfig, since time.Time) (bool, error) {
	if resolveCursorAccessToken(acct) != "" {
		return true, nil
	}
	return shared.AnyPathModifiedAfter([]string{statusFilePath(acct)}, since), nil
}

func projectSnapshot(snap *core.UsageSnapshot, payload statusLinePayload) {
	snap.Timestamp = time.Now().UTC()
	receivedAt := snap.Timestamp
	if !payload.ReceivedAt.IsZero() {
		receivedAt = payload.ReceivedAt.UTC()
		snap.SetAttribute("status_line_received_at", receivedAt.Format(time.RFC3339))
		snap.Raw["status_line_received_at"] = receivedAt.Format(time.RFC3339)
	}
	snap.Status = statusFromQuota(payload)

	email := payload.Email
	if email == "" && payload.AuthInfo != nil {
		email = payload.AuthInfo.Email
	}
	worktree := ""
	if payload.Worktree != nil {
		worktree = payload.Worktree.Name
	}
	modelID := strings.TrimSpace(payload.Model.ID)
	modelName := cmp.Or(strings.TrimSpace(payload.Model.DisplayName), modelID)
	shared.SetNonEmpty(snap.Attributes, map[string]string{
		"model_id":      modelID,
		"model":         modelName,
		"model_param":   payload.Model.ParamSummary,
		"workspace":     core.FirstNonEmpty(payload.Workspace.CurrentDir, payload.Workspace.ProjectDir, payload.CWD),
		"session_id":    payload.SessionID,
		"session_name":  payload.SessionName,
		"cli_version":   payload.Version,
		"plan_tier":     payload.PlanTier,
		"account_email": email,
		"worktree":      worktree,
	})
	shared.SetNonEmpty(snap.Raw, map[string]string{"account_email": email, "agent_state": payload.AgentState})

	projectQuotaMetrics(snap, payload, receivedAt)
	if q, ok := snap.Metrics["quota"]; ok {
		snap.Metrics["cursor_plan_usage"] = q
		snap.Metrics["plan_percent_used"] = q
	}

	snap.Message = "Cursor CLI status line"
	if modelName != "" {
		snap.Message = fmt.Sprintf("Cursor CLI (%s)", modelName)
	}
}

func projectQuotaMetrics(snap *core.UsageSnapshot, payload statusLinePayload, receivedAt time.Time) {
	worst, worstName := 2.0, ""
	for _, name := range slices.Sorted(maps.Keys(payload.Quota)) {
		quota := payload.Quota[name]
		_, remaining, ok := shared.ApplyQuota(snap, name, quota, receivedAt, time.Now().UTC())
		if ok && !quota.Disabled && remaining < worst {
			worst, worstName = remaining, name
		}
	}
	if worst <= 1 {
		snap.Metrics["quota"] = shared.Percent(worst*100, "quota")
		shared.SetReset(snap, "quota", payload.Quota[worstName].ResetAt(receivedAt))
	}
}

func statusFromQuota(payload statusLinePayload) core.Status {
	if used := payload.ContextWindow.UsedPercentage; used != nil && *used >= 85 {
		if *used >= 100 {
			return core.StatusLimited
		}
		return core.StatusNearLimit
	}
	worst, _ := shared.WorstQuota(payload.Quota)
	return shared.FractionStatus(worst)
}

type statusLinePayload struct {
	SessionID   string `json:"session_id"`
	SessionName string `json:"session_name"`
	CWD         string `json:"cwd"`
	Model       struct {
		ID           string `json:"id"`
		DisplayName  string `json:"display_name"`
		ParamSummary string `json:"param_summary"`
	} `json:"model"`
	Workspace struct {
		CurrentDir string `json:"current_dir"`
		ProjectDir string `json:"project_dir"`
	} `json:"workspace"`
	Version       string `json:"version"`
	ContextWindow struct {
		UsedPercentage *float64 `json:"used_percentage"`
	} `json:"context_window"`
	Worktree *struct {
		Name string `json:"name"`
	} `json:"worktree"`
	Quota      map[string]shared.Quota `json:"quota"`
	AgentState string                  `json:"agent_state"`
	PlanTier   string                  `json:"plan_tier"`
	Email      string                  `json:"email"`
	AuthInfo   *struct {
		Email string `json:"email"`
	} `json:"auth_info"`
	ReceivedAt time.Time `json:"received_at"`
}
