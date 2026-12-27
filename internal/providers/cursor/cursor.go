package cursor

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

const providerID = "cursor"

// Provider exposes Cursor plan usage from the DashboardService API and
// signed-in state from cli-config.json.
type Provider struct {
	shared.Base
}

// New returns the Cursor provider.
func New() *Provider {
	return &Provider{
		Base: shared.NewBase(core.ProviderSpec{
			ID:   providerID,
			Name: "Cursor IDE",
			Dashboard: core.DashboardWidget{
				{"plan_percent_used", "Included"},
				{"plan_auto_percent_used", "Auto"},
				{"plan_api_percent_used", "API"},
				{"quota", "Cursor Quota"},
			},
		}),
	}
}

// Fetch reads Cursor's signed-in config and fetches live plan usage.
func (p *Provider) Fetch(ctx context.Context, acct core.AccountConfig) (core.UsageSnapshot, error) {
	snap := core.NewUsageSnapshot(p.ID(), acct.ID)
	if err := ctx.Err(); err != nil {
		return snap, err
	}

	signedIn := applyCLIConfig(&snap, cliConfigDir(acct))
	if !signedIn {
		snap.Status = core.StatusAuth
		snap.Message = "Not signed in to Cursor"
	}
	p.applyLivePlanUsage(ctx, acct, &snap)
	if _, ok := snap.Metrics["plan_percent_used"]; ok && !signedIn && snap.Message == "Not signed in to Cursor" {
		snap.Message = ""
	}
	return snap, nil
}

// cliConfigDir finds the account's .cursor directory: its configured one, its
// box's, or ~/.cursor for the default account.
func cliConfigDir(acct core.AccountConfig) string {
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
	if acct.ID == "" || acct.ID == providerID {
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
			Email  string `json:"email"`
			AuthID string `json:"authId"`
		} `json:"authInfo"`
	}
	if configDir == "" || !shared.ReadJSON(filepath.Join(configDir, "cli-config.json"), &cfg) ||
		(cfg.AuthInfo.Email == "" && cfg.AuthInfo.AuthID == "") {
		return false
	}
	snap.Status = core.StatusOK
	snap.Timestamp = time.Now().UTC()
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
	if _, ok := snap.Metrics["plan_percent_used"]; ok && !live.ResetAt.IsZero() {
		snap.Resets["quota"] = live.ResetAt
	}
	if planBucketHitMonthlyLimit(live) && snap.Status != core.StatusError {
		snap.Status = core.StatusLimited
		snap.Message = "Monthly usage has been hit"
	}
	snap.SetAttribute("plan_tier", live.PlanName)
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
// accounts always poll: plan usage comes from the Dashboard API. Unsigned
// accounts watch cli-config.json for a sign-in.
func (p *Provider) HasChanged(acct core.AccountConfig, since time.Time) (bool, error) {
	if resolveCursorAccessToken(acct) != "" {
		return true, nil
	}
	dir := cliConfigDir(acct)
	if dir == "" {
		return false, nil
	}
	return shared.AnyPathModifiedAfter([]string{filepath.Join(dir, "cli-config.json")}, since), nil
}
