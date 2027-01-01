package providers

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

var antigravity = core.Provider{
	ID: "antigravity", Name: "Antigravity CLI",
	Quotas: [][2]string{
		{"quota_gemini_5h", "Gemini"},
		{"quota_gemini_weekly", "Gemini"},
		{"quota_claude_5h", "Claude/Opus"},
		{"quota_claude_weekly", "Claude/Opus"},
	},
	MinInterval: 2 * time.Minute, // each poll starts agy
	Timeout:     time.Minute,
	Fetch:       fetchAntigravity,
}

// agyTurn lets one agy run at a time: each takes some 280 MB.
var agyTurn = make(chan struct{}, 1)

// agyUsage asks agy for its quotas. Google's terms allow its OAuth tokens only
// in its own tools, so agentusage doesn't read them or call the API itself.
func agyUsage(ctx context.Context, acct core.AccountConfig) (data []byte, err error) {
	env, err := agyEnv(acct)
	if err != nil {
		return nil, err
	}
	select {
	case agyTurn <- struct{}{}:
		defer func() { <-agyTurn }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	bin := FindBinary("agy")
	if bin == "" {
		return nil, errors.New("the Antigravity CLI (agy) isn't installed")
	}
	cmd := exec.CommandContext(ctx, bin, "usage", "--json")
	cmd.Env = append(append(os.Environ(), "BROWSER=true"), env...) // never open a browser
	cmd.Dir = os.TempDir()
	cmd.WaitDelay = time.Second
	data, err = cmd.Output()
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) && ctx.Err() == nil {
		switch reason := string(exit.Stderr); {
		case strings.Contains(reason, "Please sign in"):
			return nil, signInError("not signed in")
		case strings.Contains(reason, `unexpected argument "usage"`):
			return nil, errors.New("agy is too old: update it to 1.5.22 or later")
		default:
			// Only the first line: links further down can hold tokens.
			reason, _, _ = strings.Cut(strings.TrimSpace(reason), "\n")
			return nil, fmt.Errorf("agy usage: %s", cmp.Or(strings.TrimPrefix(linkRe.ReplaceAllString(reason, "(link)"), "Error: "), err.Error()))
		}
	}
	if err != nil {
		return nil, fmt.Errorf("agy usage: %w", cmp.Or(ctx.Err(), err))
	}
	return data, nil
}

func fetchAntigravity(ctx context.Context, acct core.AccountConfig, last core.UsageSnapshot) (core.UsageSnapshot, error) {
	snap := core.NewUsageSnapshot(acct.Provider, acct.ID)
	data, err := agyUsage(ctx, acct)
	if needsSignIn(err) {
		snap.Status, snap.Message = core.StatusAuth, signInMessage("Antigravity", acct.ID)
	}
	if err != nil {
		return snap, err
	}
	var report struct {
		Command struct {
			Data struct {
				Groups []struct {
					Buckets []struct {
						ID                string
						RemainingFraction *float64  `json:"remaining_fraction"`
						ResetTime         time.Time `json:"reset_time"`
						Disabled          bool
					}
				}
			}
		}
	}
	if err := json.Unmarshal(data, &report); err != nil {
		return snap, fmt.Errorf("agy usage: %w", err)
	}

	// left is the unused share (0-1) of one quota window.
	type bucket struct {
		left  float64
		reset time.Time
	}
	now, buckets := time.Now(), map[string]bucket{}
	for _, group := range report.Command.Data.Groups {
		for _, b := range group.Buckets {
			// A used-up weekly limit disables the 5h one, which still reports 100%.
			if b.ID == "" || b.RemainingFraction == nil || b.Disabled {
				continue
			}
			if b.ResetTime.Unix() <= 0 { // 1970 stands for no reset
				b.ResetTime = time.Time{}
			}
			buckets[b.ID] = bucket{*b.RemainingFraction, b.ResetTime}
		}
	}
	if len(buckets) == 0 {
		return snap, errors.New("agy usage reported no quotas")
	}

	// Gemini and Claude/GPT models draw on separate pools, and while both exist
	// the healthier one can still be used.
	const none = 2.0
	gemini, other, all, allReset := none, none, none, time.Time{}
	for _, name := range slices.Sorted(maps.Keys(buckets)) {
		b := buckets[name]
		if !b.reset.IsZero() && !b.reset.After(now) {
			b = bucket{left: 1}
		}
		name = strings.Trim(nonAlphanumeric.ReplaceAllString(strings.ToLower(name), "_"), "_")
		window := "quota"
		if strings.Contains(name, "5h") {
			window = "5h"
		} else if strings.Contains(name, "weekly") || strings.Contains(name, "7d") {
			window = "7d"
		}
		snap.SetQuota("quota_"+name, window, b.left*100, b.reset)
		if period, ok := strings.CutPrefix(name, "3p_"); ok {
			snap.SetQuota("quota_claude_"+period, window, b.left*100, b.reset)
		}
		if strings.Contains(name, "gemini") {
			gemini = min(gemini, b.left)
		} else {
			other = min(other, b.left)
		}
		if b.left < all {
			all, allReset = b.left, b.reset
		}
	}
	// A weekly report alone means the 5h window is untouched, unless the
	// weekly quota is gone.
	for _, pool := range []string{"gemini", "claude", "3p"} {
		weekly, hasWeekly := snap.Metrics["quota_"+pool+"_weekly"]
		if _, has5h := snap.Metrics["quota_"+pool+"_5h"]; hasWeekly && !has5h {
			left := 100.0
			if weekly.Left() <= 0 {
				left = 0
			}
			snap.SetQuota("quota_"+pool+"_5h", "5h", left, time.Time{})
		}
	}
	// While the 5h limit binds, the weekly reset goes unreported.
	const weekly = "quota_gemini_weekly"
	if _, ok := snap.Metrics[weekly]; ok && snap.Resets[weekly].IsZero() && last.Resets[weekly].After(now) {
		snap.Resets[weekly] = last.Resets[weekly]
	}

	overall := all
	if gemini != none && other != none {
		overall = max(gemini, other)
	}
	snap.SetQuota("quota", "quota", overall*100, allReset)
	snap.Message = "Antigravity quota"
	switch {
	case overall <= 0:
		snap.Status = core.StatusLimited
	case overall < 0.15:
		snap.Status = core.StatusNearLimit
	default:
		snap.Status = core.StatusOK
	}
	return snap, nil
}

var (
	nonAlphanumeric = regexp.MustCompile(`[^a-z0-9]+`)
	linkRe          = regexp.MustCompile(`https?://\S+`)
)

// AccountStatus says for `agentusage list` how far an account is set up.
func AccountStatus(acct core.AccountConfig) string {
	if acct.Provider == "antigravity" {
		profile := filepath.Dir(acct.ConfigDir)
		token := filepath.Join(acct.ConfigDir, "antigravity-oauth-token")
		if acct.AuthFile != "" || core.FileExists(token) || core.FileExists(token+"-unified") {
			return "Ready"
		}
		if acct.Box != "" {
			for _, file := range []string{"oauth_creds.json", "gemini-credentials.json"} {
				if core.FileExists(filepath.Join(profile, file)) {
					return "Authenticated"
				}
			}
			return "Initialized"
		}
	}
	creds, _ := config.LoadCredentials()
	if acct.AuthFile != "" || acct.Binary != "" || creds.OAuth[acct.ID].AccessToken != "" {
		return "Ready"
	}
	return "Configured"
}
