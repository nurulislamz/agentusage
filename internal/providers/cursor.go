package providers

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

var cursor = core.Provider{
	ID: "cursor", Name: "Cursor IDE",
	Quotas: [][2]string{
		{"plan_percent_used", "Included"},
		{"plan_auto_percent_used", "Auto"},
		{"plan_api_percent_used", "API"},
	},
	MinInterval: 30 * time.Second,
	Fetch:       fetchCursor,
}

func fetchCursor(ctx context.Context, acct core.AccountConfig, _ core.UsageSnapshot) (core.UsageSnapshot, error) {
	snap := core.NewUsageSnapshot(acct.Provider, acct.ID)
	var cli, auth object
	_ = readJSON(filepath.Join(acct.ConfigDir, "cli-config.json"), &cli)
	_ = readJSON(cmp.Or(acct.AuthFile, filepath.Join(filepath.Dir(acct.ConfigDir), ".config", "cursor", "auth.json")), &auth)
	token := auth.str("accessToken")
	if token == "" {
		snap.Status, snap.Message = core.StatusAuth, "Not signed in to Cursor"
		if cli.obj("authInfo").str("email", "authId") != "" {
			snap.Status, snap.Message = core.StatusOK, "" // signed in, but the token is out of reach
		}
		return snap, nil
	}

	// Cursor's dashboard API speaks Connect JSON.
	call := func(method string) (out object, err error) {
		base := strings.TrimRight(cmp.Or(acct.BaseURL, "https://api2.cursor.sh"), "/")
		err = request(ctx, base+"/aiserver.v1.DashboardService/"+method, token, map[string]string{"Connect-Protocol-Version": "1"}, struct{}{}, &out)
		if err != nil {
			err = fmt.Errorf("%s: %w", method, err)
		}
		return out, err
	}
	period, err := call("GetCurrentPeriodUsage")
	if httpStatus(err) == http.StatusUnauthorized {
		snap.Status, snap.Message = core.StatusAuth, "Cursor session expired: use Re-Auth under providers in the web dashboard"
	}
	if err != nil {
		return snap, err
	}
	plan, _ := call("GetPlanInfo")
	info := plan.obj("planInfo")
	snap.SetAttribute("plan_tier", cmp.Or(plan.str("planName"), info.str("planName")))
	reset := period.time("billingCycleEnd")
	for _, o := range []object{plan, info} {
		if reset.IsZero() {
			reset = o.time("billingCycleEnd")
		}
	}
	snap.Status = core.StatusOK
	for _, q := range [][3]string{
		{"plan_percent_used", "totalPercentUsed", "planPercentUsed"},
		{"plan_auto_percent_used", "autoPercentUsed", "planAutoPercentUsed"},
		{"plan_api_percent_used", "apiPercentUsed", "planApiPercentUsed"},
	} {
		used, ok := period.obj("planUsage").num(q[1])
		if !ok {
			used, _ = period.num(q[2]) // older answers, where 0 means not reported
			ok = used != 0
		}
		if ok {
			snap.SetQuota(q[0], "monthly", 100-used, reset)
		}
		if used >= 100 && q[0] != "plan_percent_used" {
			snap.Status, snap.Message = core.StatusLimited, "Monthly usage has been hit"
		}
	}
	return snap, nil
}
