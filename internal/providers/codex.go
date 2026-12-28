package providers

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

var codex = core.Provider{
	ID: "codex", Name: "Codex",
	Quotas: [][2]string{
		{"codex_credit_percent_used", "Credits Used %"},
		{"rate_limit_primary", "Quota"},
		{"rate_limit_secondary", "Quota"},
		{"rate_limit_code_review_primary", "Code Review"},
	},
	Fetch: fetchCodex,
}

// fetchCodex asks the usage API, and the Codex CLI for a credit allowance.
// Without the API it falls back to the CLI's limits, or those in the newest
// session log.
func fetchCodex(ctx context.Context, acct core.AccountConfig, _ core.UsageSnapshot) (core.UsageSnapshot, error) {
	snap := core.NewUsageSnapshot(acct.Provider, acct.ID)
	note := func(key string, err error) bool {
		if err != nil {
			snap.Diagnostics[key] = err.Error()
		}
		return err == nil
	}

	var auth, usage object
	authErr := readJSON(cmp.Or(acct.AuthFile, filepath.Join(acct.ConfigDir, "auth.json")), &auth)
	tokens := auth.obj("tokens")
	token, live, credits := tokens.str("access_token"), false, false
	var liveErr error
	if token != "" {
		headers := map[string]string{"Accept": "application/json", "User-Agent": "codex-cli"}
		if id := cmp.Or(tokens.str("account_id"), auth.str("account_id")); id != "" {
			headers["ChatGPT-Account-Id"] = id
		}
		liveErr = explain(request(ctx, codexUsageURL(acct), token, headers, nil, &usage))
		live = note("quota_api_error", liveErr)
		// The limits are at the top level, under rate_limit_status, or both.
		for _, limits := range []object{usage, usage.obj("rate_limit_status")} {
			snap.SetAttribute("plan_type", limits.str("plan_type"))
			codexWindows(&snap, "rate_limit", limits.obj("rate_limit"))
			codexWindows(&snap, "rate_limit_code_review", limits.obj("code_review_rate_limit"))
			extras, _ := limits["additional_rate_limits"].([]any)
			for _, extra := range extras {
				extra, _ := extra.(map[string]any)
				name := object(extra).str("metered_feature", "limit_name")
				name = strings.Trim(nonAlphanumeric.ReplaceAllString(strings.ToLower(name), "_"), "_")
				if name != "codex" {
					codexWindows(&snap, "rate_limit_"+cmp.Or(name, "unknown"), object(extra).obj("rate_limit"))
				}
			}
			credits = codexCredits(&snap, limits) || credits
		}
	}
	local := false
	if !live {
		limits, err := codexSession(filepath.Join(acct.ConfigDir, "sessions"))
		if local = note("session_error", err); local {
			snap.SetAttribute("plan_type", limits.str("plan_type"))
			codexWindows(&snap, "rate_limit", limits)
			credits = codexCredits(&snap, limits)
		}
	}
	cli := false
	if authErr == nil && !(live && credits) {
		reply, err := codexAppServer(ctx, acct)
		if cli = note("cli_rate_limits_error", err); cli {
			reports := []object{reply.obj("rateLimits", "rate_limits")}
			byID := reply.obj("rateLimitsByLimitId", "rate_limits_by_limit_id")
			for _, id := range slices.Sorted(maps.Keys(byID)) {
				reports = append(reports, byID.obj(id))
			}
			if !live {
				codexWindows(&snap, "rate_limit", reports[0])
			}
			credits = false
			for _, limits := range reports {
				snap.SetAttribute("plan_type", limits.str("planType", "plan_type"))
				credits = credits || codexCredits(&snap, limits)
			}
		}
	}
	// The ID token names the plan too.
	if parts := strings.Split(tokens.str("id_token"), "."); len(parts) == 3 {
		var claims object
		payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
		_ = json.Unmarshal(payload, &claims)
		snap.SetAttribute("plan_type", claims.obj("https://api.openai.com/auth").str("chatgpt_plan_type"))
	}

	switch status := httpStatus(liveErr); {
	case (live || cli || local) && (liveErr == nil || len(snap.Metrics) > 0):
		snap.Message = "Codex live usage data"
		if local && !cli {
			snap.Message = "Codex CLI session data"
		}
		worst := 0.0
		for _, m := range snap.Metrics {
			worst = max(worst, m.Used/m.Limit*100)
		}
		snap.Status = core.StatusOK
		if worst >= 100 {
			snap.Status = core.StatusLimited
		} else if worst >= 90 {
			snap.Status = core.StatusNearLimit
		}
		return snap, nil
	case status == http.StatusUnauthorized, status == http.StatusForbidden, liveErr == nil && acct.Box != "":
		command := "codex login"
		if acct.Box != "" {
			command = "codex-box " + acct.Box
		}
		snap.Status, snap.Message = core.StatusAuth, "Codex auth required — run `"+command+"` to sign in"
		return snap, liveErr
	case liveErr == nil:
		snap.Status, snap.Message = core.StatusUnknown, "No Codex usage data found"
	}
	return snap, liveErr
}

var codexBaseURLRe = regexp.MustCompile(`(?m)^\s*chatgpt_base_url\s*=\s*["']?([^"'\s#]+)`)

// codexUsageURL builds on the account's URL, config.toml's, or the default.
func codexUsageURL(acct core.AccountConfig) string {
	base := acct.BaseURL
	if base == "" {
		data, _ := os.ReadFile(filepath.Join(acct.ConfigDir, "config.toml"))
		if m := codexBaseURLRe.FindSubmatch(data); m != nil {
			base = string(m[1])
		}
	}
	base = strings.TrimRight(cmp.Or(base, "https://chatgpt.com"), "/")
	if base == "https://chatgpt.com" || base == "https://chat.openai.com" {
		base += "/backend-api"
	}
	if strings.Contains(base, "/backend-api") {
		return base + "/wham/usage"
	}
	return base + "/api/codex/usage"
}

// codexWindows records the primary and secondary window of one limit.
func codexWindows(snap *core.UsageSnapshot, key string, limit object) {
	for name, period := range map[string]string{"primary": "5h", "secondary": "7d"} {
		window := limit.obj(name+"_window", name)
		left, ok := window.num("remaining_percent")
		if used, known := window.num("used_percent", "usedPercent"); known {
			left, ok = 100-used, true
		}
		if !ok {
			continue
		}
		minutes, _ := window.num("window_minutes", "windowDurationMins")
		if seconds, _ := window.num("limit_window_seconds"); seconds > 0 {
			minutes = math.Ceil(seconds / 60)
		}
		if m := int(minutes); m >= 24*60 && m%(24*60) == 0 {
			period = fmt.Sprintf("%dd", m/(24*60))
		} else if m >= 60 && m%60 == 0 {
			period = fmt.Sprintf("%dh", m/60)
		} else if m > 0 {
			period = fmt.Sprintf("%dm", m)
		}
		reset := window.time("reset_at", "resets_at", "resetsAt")
		if after, _ := window.num("reset_after_seconds"); reset.IsZero() && after > 0 {
			reset = time.Now().Add(time.Duration(after) * time.Second).Truncate(time.Second)
		}
		snap.SetQuota(key+"_"+name, period, left, reset)
	}
}

// codexCredits records the credit allowance of business plans, if there is one.
func codexCredits(snap *core.UsageSnapshot, limits object) bool {
	credits := limits.obj("individualLimit", "individual_limit")
	limit, _ := credits.num("limit")
	used, ok := credits.num("used")
	if left, known := credits.num("remaining_percent", "remainingPercent"); !ok && known {
		used, ok = limit*(100-left)/100, true
	}
	if !ok || limit <= 0 {
		return false
	}
	used = min(max(used, 0), limit)
	snap.Metrics["codex_credit_limit"] = core.Metric{Limit: limit, Used: used, Unit: "credits", Window: "current-period"}
	snap.SetQuota("codex_credit_percent_used", "current-period", 100-used/limit*100, credits.time("resets_at", "resetsAt"))
	return true
}

// codexSession returns the limits Codex last wrote to its newest session log.
func codexSession(dir string) (object, error) {
	newest, modTime := "", time.Time{}
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && strings.EqualFold(filepath.Ext(path), ".jsonl") {
			if info, err := d.Info(); err == nil && !info.IsDir() && info.ModTime().After(modTime) {
				newest, modTime = path, info.ModTime()
			}
		}
		return nil // skip what can't be read
	})
	if newest == "" {
		return nil, fmt.Errorf("no session logs in %s", dir)
	}
	f, err := os.Open(newest)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, err
	}
	// Logs can be very large, and the last report is near the end.
	for tail := int64(512 << 10); ; tail *= 2 {
		tail = min(tail, size)
		data := make([]byte, tail)
		if _, err := f.ReadAt(data, size-tail); err != nil && err != io.EOF {
			return nil, err
		}
		for _, line := range slices.Backward(bytes.Split(data, []byte("\n"))) {
			var event object
			if bytes.Contains(line, []byte(`"token_count"`)) && json.Unmarshal(line, &event) == nil &&
				event.str("type") == "event_msg" && event.obj("payload").str("type") == "token_count" {
				return event.obj("payload").obj("rate_limits"), nil
			}
		}
		if tail == size {
			return nil, errors.New("no token_count events in latest session")
		}
	}
}

// codexAppServer asks a short-lived `codex app-server` for the account's rate
// limits over its line-delimited JSON-RPC.
func codexAppServer(ctx context.Context, acct core.AccountConfig) (object, error) {
	// Not cut short with ctx, which could lose a sign-in Codex is renewing.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cmp.Or(acct.Binary, "codex"), "-s", "read-only", "-a", "never", "app-server")
	cmd.Env = append(os.Environ(), "CODEX_HOME="+acct.ConfigDir)
	stdin, inErr := cmd.StdinPipe()
	stdout, outErr := cmd.StdoutPipe()
	if err := errors.Join(inErr, outErr, cmd.Start()); err != nil {
		return nil, err
	}
	defer cmd.Wait()
	defer cancel() // kills it

	lines := bufio.NewScanner(stdout)
	lines.Buffer(nil, 512<<10)
	// ask sends a request and skips notifications until its answer.
	ask := func(id float64, request string) (object, error) {
		if _, err := io.WriteString(stdin, request+"\n"); err != nil {
			return nil, err
		}
		for lines.Scan() {
			var msg object
			if json.Unmarshal(lines.Bytes(), &msg) != nil || msg["id"] != id {
				continue
			}
			if msg["error"] != nil {
				return nil, fmt.Errorf("app-server: %v", msg["error"])
			}
			return msg.obj("result"), nil
		}
		return nil, cmp.Or(ctx.Err(), lines.Err(), io.ErrUnexpectedEOF)
	}
	if _, err := ask(1, `{"id":1,"method":"initialize","params":{"clientInfo":{"name":"agentusage","version":"dev"}}}`); err != nil {
		return nil, err
	}
	return ask(2, `{"method":"initialized","params":{}}`+"\n"+`{"id":2,"method":"account/rateLimits/read","params":{}}`)
}
