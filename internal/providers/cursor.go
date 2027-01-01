package providers

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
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
	token := ""
	// Cursor's dashboard API speaks Connect JSON.
	call := func(method string) (out object, err error) {
		base := strings.TrimRight(cmp.Or(acct.BaseURL, cursorURL), "/")
		err = request(ctx, base+"/aiserver.v1.DashboardService/"+method, token, map[string]string{"Connect-Protocol-Version": "1"}, struct{}{}, &out)
		if err != nil {
			err = fmt.Errorf("%s: %w", method, err)
		}
		return out, err
	}
	var period object
	err := cursorApp.call(ctx, acct.ID, func() (string, error) {
		var auth object
		err := readJSON(cmp.Or(acct.AuthFile, filepath.Join(filepath.Dir(acct.ConfigDir), ".config", "cursor", "auth.json")), &auth)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("reading the Cursor sign-in: %w", err)
		}
		if auth.str("accessToken") == "" {
			return "", signInError("not signed in")
		}
		return auth.str("accessToken"), nil
	}, func(t string) (err error) {
		token = t
		period, err = call("GetCurrentPeriodUsage")
		return err
	})
	if needsSignIn(err) {
		snap.Status, snap.Message = core.StatusAuth, signInMessage("Cursor", acct.ID)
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

// agentusage's own sign-in, the way Cursor's CLI does it.

const cursorClientID = "KbZUR41cY7W6zRSdpSUJ7I7mLYBKOCmB"

// Variable so tests can point it at their own server.
var cursorURL = "https://api2.cursor.sh"

var cursorApp = oauthApp{
	// The access token is also the refresh token, so an expired one can't be renewed.
	lead: 7 * 24 * time.Hour,
	renew: func(ctx context.Context, refreshToken string) (config.OAuthToken, error) {
		token, err := requestToken(ctx, cursorURL+"/oauth/token", nil, map[string]string{
			"grant_type":    "refresh_token",
			"client_id":     cursorClientID,
			"refresh_token": refreshToken,
		})
		token.RefreshToken = cmp.Or(token.RefreshToken, token.AccessToken)
		return token, err
	},
}

func startCursorLogin() WebLogin {
	// The same formats as Cursor's CLI: a version 4 UUID and 43 characters.
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	id, verifier := fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:]), (rand.Text() + rand.Text())[:43]
	page := url.Values{"challenge": {pkceChallenge(verifier)}, "uuid": {id}, "mode": {"login"}, "redirectTarget": {"cli"}}
	return WebLogin{
		URL: "https://cursor.com/loginDeepControl?" + page.Encode(),
		wait: func(ctx context.Context) (config.OAuthToken, error) {
			var reply object
			err := pollLogin(ctx, 2*time.Second, func() error {
				return request(ctx, cursorURL+"/auth/poll?"+url.Values{"uuid": {id}, "verifier": {verifier}}.Encode(), "", nil, nil, &reply)
			})
			access := reply.str("accessToken")
			if err == nil && access == "" {
				err = errors.New("no access token in the answer")
			}
			return newOAuthToken(access, cmp.Or(reply.str("refreshToken"), access), "", jwtClaims(access).time("exp")), err
		},
	}
}
