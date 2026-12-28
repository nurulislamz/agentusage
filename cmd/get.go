package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/daemon"
)

type poolMetric struct {
	Limit     *float64   `json:"limit,omitempty"`
	Used      *float64   `json:"used,omitempty"`
	Remaining *float64   `json:"remaining,omitempty"`
	Unit      string     `json:"unit,omitempty"`
	Window    string     `json:"window,omitempty"`
	ResetsAt  *time.Time `json:"resets_at,omitempty"`
	ResetsIn  string     `json:"resets_in,omitempty"`
}

type getResponse struct {
	ID        string                `json:"id"`
	Provider  string                `json:"provider"`
	Status    string                `json:"status"`
	Window    string                `json:"window"`
	Limit     *float64              `json:"limit,omitempty"`
	Used      *float64              `json:"used,omitempty"`
	Remaining *float64              `json:"remaining,omitempty"`
	Unit      string                `json:"unit,omitempty"`
	ResetsAt  *time.Time            `json:"resets_at,omitempty"`
	ResetsIn  string                `json:"resets_in,omitempty"`
	Pools     map[string]poolMetric `json:"pools,omitempty"`
	Message   string                `json:"message,omitempty"`
}

type getOptions struct {
	window  string
	format  string
	plain   bool
	timeout time.Duration
}

func newGetCommand() *cobra.Command {
	var opts getOptions

	cmd := &cobra.Command{
		Use:   "get <id>",
		Short: "Get the usage left and limits for a box or account (5h limit by default)",
		Long: `Retrieve the current quota and usage left for a specified box or account ID.

Defaults to the 5-hour usage limit window.
Output is formatted as JSON by default for seamless AI deserialization and scripting.
Pass --plain to get just the remaining percentage (e.g. '85%') for shell prompts or tmux.`,
		Example: strings.Join([]string{
			"  agentusage get antigravity-nurulz",
			"  agu get nurulz",
			"  agu get antigravity-nurulz --plain",
			"  agu get antigravity-nurulz --window weekly",
			"  agu get antigravity-nurulz --format table",
		}, "\n"),
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			return runGet(os.Stdout, args[0], opts)
		},
	}

	fl := cmd.Flags()
	fl.StringVarP(&opts.window, "window", "w", "5h", "usage window: 5h (default), weekly, session, or all")
	fl.StringVar(&opts.format, "format", "json", "output format: json (default), plain, or table")
	fl.BoolVarP(&opts.plain, "plain", "p", false, "output remaining percentage only (e.g. 85%)")
	fl.DurationVar(&opts.timeout, "timeout", 10*time.Second, "fetch timeout")

	return cmd
}

func runGet(out io.Writer, id string, opts getOptions) error {
	cfg, err := config.Load()
	if err != nil {
		cfg = config.DefaultConfig()
	}

	accounts := daemon.ResolveAccounts(&cfg)
	acct, ok := findAccount(accounts, id)
	if !ok {
		return fmt.Errorf("unknown account or box %q; run 'agentusage list' (or 'agu list') to see available IDs", id)
	}

	timeout := opts.timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	snap, err := fetchAccountSnapshot(ctx, acct)
	if err != nil {
		return fmt.Errorf("fetch usage for %s (%s): %w", acct.ID, acct.Provider, err)
	}

	resp := buildGetResponse(acct, snap, opts.window)

	format := strings.ToLower(strings.TrimSpace(opts.format))
	if opts.plain {
		format = "plain"
	}
	if format == "" {
		format = "json"
	}

	switch format {
	case "json":
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(resp)

	case "plain":
		if resp.Remaining != nil {
			unit := resp.Unit
			if unit == "" {
				unit = "%"
			}
			fmt.Fprintf(out, "%.0f%s\n", *resp.Remaining, unit)
		} else if resp.Message != "" {
			fmt.Fprintln(out, resp.Message)
		} else {
			fmt.Fprintln(out, "unknown")
		}
		return nil

	case "table":
		w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintf(w, "Account ID:\t%s\n", resp.ID)
		fmt.Fprintf(w, "Provider:\t%s\n", resp.Provider)
		fmt.Fprintf(w, "Status:\t%s\n", resp.Status)
		fmt.Fprintf(w, "Window:\t%s\n", resp.Window)
		if resp.Remaining != nil {
			fmt.Fprintf(w, "Remaining:\t%.1f%s\n", *resp.Remaining, resp.Unit)
		}
		if resp.Used != nil {
			fmt.Fprintf(w, "Used:\t%.1f%s\n", *resp.Used, resp.Unit)
		}
		if resp.ResetsIn != "" {
			fmt.Fprintf(w, "Resets In:\t%s\n", resp.ResetsIn)
		}
		if len(resp.Pools) > 0 {
			fmt.Fprintln(w, "\nPools:")
			for _, poolName := range slices.Sorted(maps.Keys(resp.Pools)) {
				p := resp.Pools[poolName]
				remStr := "-"
				if p.Remaining != nil {
					remStr = fmt.Sprintf("%.1f%s", *p.Remaining, p.Unit)
				}
				resetStr := p.ResetsIn
				if resetStr == "" {
					resetStr = "unknown"
				}
				fmt.Fprintf(w, "  %s:\t%s remaining\t(resets in %s)\n", poolName, remStr, resetStr)
			}
		}
		return w.Flush()

	default:
		return fmt.Errorf("unknown format %q (supported: json, plain, table)", format)
	}
}

func findAccount(accounts []core.AccountConfig, target string) (core.AccountConfig, bool) {
	trimmed := strings.TrimSpace(target)
	if trimmed == "" {
		return core.AccountConfig{}, false
	}

	// 1. Exact ID match
	for _, a := range accounts {
		if strings.EqualFold(a.ID, trimmed) {
			return a, true
		}
	}

	// 2. Antigravity box ID match: e.g. "nurulz" -> "antigravity-nurulz"
	for _, a := range accounts {
		if strings.EqualFold(a.ID, "antigravity-"+trimmed) {
			return a, true
		}
	}

	// 3. Antigravity short-name alias: e.g. "agy-chaos" -> "antigravity-chaos"
	if strings.HasPrefix(strings.ToLower(trimmed), "agy-") {
		boxName := trimmed[4:]
		for _, a := range accounts {
			if strings.EqualFold(a.ID, "antigravity-"+boxName) {
				return a, true
			}
		}
	}

	// 4. Slash or colon delimiter alias: e.g. "cursor/physics" -> "cursor-physics"
	if strings.ContainsAny(trimmed, "/:") {
		normalized := strings.NewReplacer("/", "-", ":", "-").Replace(trimmed)
		if acct, ok := findAccount(accounts, normalized); ok {
			return acct, true
		}
	}

	// 5. Antigravity box hint match
	for _, a := range accounts {
		if a.Provider == "antigravity" {
			if box := a.Hint("box_name", ""); box != "" && strings.EqualFold(box, trimmed) {
				return a, true
			}
		}
	}

	// 6. Other box name match: e.g. "nurulz" matching "cursor-nurulz"
	for _, a := range accounts {
		if box := a.Hint("box_name", ""); box != "" && strings.EqualFold(box, trimmed) {
			return a, true
		}
		if strings.EqualFold(strings.TrimPrefix(a.ID, a.Provider+"-"), trimmed) {
			return a, true
		}
	}

	// 7. Unique case-insensitive prefix match
	lower := strings.ToLower(trimmed)
	var matches []core.AccountConfig
	for _, a := range accounts {
		if strings.HasPrefix(strings.ToLower(a.ID), lower) {
			matches = append(matches, a)
		}
	}
	if len(matches) == 1 {
		return matches[0], true
	}

	return core.AccountConfig{}, false
}

var ensureDaemonClientFunc = func(ctx context.Context) (*daemon.Client, error) {
	return daemon.EnsureRunning(ctx, daemon.ResolveSocketPath(), core.DebugEnabled())
}

func fetchAccountSnapshot(ctx context.Context, acct core.AccountConfig) (core.UsageSnapshot, error) {
	client, err := ensureDaemonClientFunc(ctx)
	if err != nil {
		return core.UsageSnapshot{}, fmt.Errorf("daemon unavailable: %w", err)
	}

	_ = client.RequestPollWait(ctx, "", false)
	if ctx.Err() != nil {
		return core.UsageSnapshot{}, ctx.Err()
	}

	snaps, err := client.ReadModel(ctx)
	if err != nil {
		return core.UsageSnapshot{}, fmt.Errorf("reading usage from daemon: %w", err)
	}

	snap, ok := snaps[acct.ID]
	if !ok {
		for id, s := range snaps {
			if strings.EqualFold(id, acct.ID) {
				snap, ok = s, true
				break
			}
		}
	}
	if !ok {
		return core.UsageSnapshot{}, fmt.Errorf("no usage snapshot found for account %q", acct.ID)
	}
	return snap, nil
}

func buildGetResponse(acct core.AccountConfig, snap core.UsageSnapshot, requestedWindow string) getResponse {
	resp := getResponse{
		ID:       acct.ID,
		Provider: acct.Provider,
		Status:   string(snap.Status),
		Window:   requestedWindow,
		Message:  snap.Message,
		Pools:    make(map[string]poolMetric),
	}
	if resp.Status == "" {
		resp.Status = "ok"
	}

	now := time.Now().UTC()
	targetWindow := strings.ToLower(strings.TrimSpace(requestedWindow))
	if targetWindow == "" {
		targetWindow = "5h"
	}

	for _, k := range slices.Sorted(maps.Keys(snap.Metrics)) {
		m := snap.Metrics[k]
		kLower := strings.ToLower(k)

		var isTargetWindow bool
		switch targetWindow {
		case "all":
			isTargetWindow = true
		case "5h":
			isTargetWindow = m.Window == "5h" || strings.Contains(kLower, "5h")
		case "weekly", "7d":
			isTargetWindow = m.Window == "7d" || strings.Contains(kLower, "weekly") || strings.Contains(kLower, "7d")
		default:
			isTargetWindow = m.Window == targetWindow || strings.Contains(kLower, targetWindow)
		}
		if !isTargetWindow {
			continue
		}

		pm := poolMetric{
			Limit:     m.Limit,
			Used:      m.Used,
			Remaining: metricRemaining(m),
			Unit:      m.Unit,
			Window:    m.Window,
		}
		if resetTime := findResetTime(snap.Resets, k); !resetTime.IsZero() {
			pm.ResetsAt = &resetTime
			pm.ResetsIn = formatDuration(resetTime.Sub(now))
		}
		resp.Pools[strings.TrimPrefix(k, "quota_")] = pm
	}

	switch {
	case targetWindow == "5h":
		selectFiveHourMetric(&resp, snap, now)
	case len(resp.Pools) > 0:
		selectFirstPoolMetric(&resp)
	default:
		applyQuotaFallback(&resp, snap, now)
	}
	return resp
}

func applyQuotaFallback(resp *getResponse, snap core.UsageSnapshot, now time.Time) {
	primary, ok := snap.Metrics["quota"]
	if !ok {
		return
	}
	resp.Limit = primary.Limit
	resp.Used = primary.Used
	resp.Remaining = primary.Remaining
	resp.Unit = primary.Unit
	resp.Window = "quota"
	if resetTime, ok := snap.Resets["quota"]; ok && !resetTime.IsZero() {
		resp.ResetsAt = &resetTime
		resp.ResetsIn = formatDuration(resetTime.Sub(now))
	}
}

func selectFiveHourMetric(resp *getResponse, snap core.UsageSnapshot, now time.Time) {
	var (
		minRemaining = math.MaxFloat64
		chosenMetric *core.Metric
		chosenReset  time.Time
	)

	activeModel := strings.ToLower(snap.Attributes["model"])

	for k, m := range snap.Metrics {
		kLower := strings.ToLower(k)
		if m.Window != "5h" && !strings.Contains(kLower, "5h") {
			continue
		}
		remaining := metricRemaining(m)
		if remaining == nil {
			continue
		}

		isModelMatch := activeModel != "" && (strings.Contains(activeModel, "gemini") && strings.Contains(kLower, "gemini") ||
			(strings.Contains(activeModel, "claude") || strings.Contains(activeModel, "sonnet")) && (strings.Contains(kLower, "claude") || strings.Contains(kLower, "3p")))

		if isModelMatch {
			chosenMetric = &m
			chosenReset = findResetTime(snap.Resets, k)
			break
		}
		if *remaining < minRemaining {
			minRemaining = *remaining
			chosenMetric = &m
			chosenReset = findResetTime(snap.Resets, k)
		}
	}

	if chosenMetric != nil {
		resp.Limit = chosenMetric.Limit
		resp.Used = chosenMetric.Used
		resp.Remaining = metricRemaining(*chosenMetric)
		resp.Unit = chosenMetric.Unit
		resp.Window = "5h"
		if !chosenReset.IsZero() {
			resp.ResetsAt = &chosenReset
			resp.ResetsIn = formatDuration(chosenReset.Sub(now))
		}
		return
	}
	applyQuotaFallback(resp, snap, now)
}

func metricRemaining(m core.Metric) *float64 {
	if m.Remaining != nil {
		return m.Remaining
	}
	if m.Limit == nil || m.Used == nil {
		return nil
	}
	remaining := math.Max(*m.Limit-*m.Used, 0)
	return &remaining
}

func isPercentUnit(unit string) bool {
	u := strings.ToLower(strings.TrimSpace(unit))
	return u == "%" || u == "percent"
}

// selectFirstPoolMetric headlines the overall plan pool when there is one,
// otherwise the pool with the least remaining (ties go to the first name).
func selectFirstPoolMetric(resp *getResponse) {
	poolNames := slices.Sorted(maps.Keys(resp.Pools))
	if len(poolNames) == 0 {
		return
	}
	pick := poolNames[0]
	if _, ok := resp.Pools["plan_percent_used"]; ok {
		pick = "plan_percent_used"
	} else {
		hasPct := slices.ContainsFunc(poolNames, func(name string) bool {
			p := resp.Pools[name]
			return p.Remaining != nil && isPercentUnit(p.Unit)
		})
		bestSet := false
		for _, name := range poolNames {
			cand := resp.Pools[name]
			if cand.Remaining == nil || (hasPct && !isPercentUnit(cand.Unit)) {
				continue
			}
			if !bestSet {
				pick, bestSet = name, true
				continue
			}
			if (hasPct || cand.Unit == resp.Pools[pick].Unit) && *cand.Remaining < *resp.Pools[pick].Remaining {
				pick = name
			}
		}
	}
	first := resp.Pools[pick]
	resp.Limit = first.Limit
	resp.Used = first.Used
	resp.Remaining = first.Remaining
	resp.Unit = first.Unit
	resp.ResetsAt = first.ResetsAt
	resp.ResetsIn = first.ResetsIn
}

func findResetTime(resets map[string]time.Time, metricKey string) time.Time {
	baseKey := strings.TrimPrefix(metricKey, "quota_")
	for _, k := range []string{metricKey, metricKey + "_reset", baseKey, baseKey + "_reset"} {
		if t, ok := resets[k]; ok && !t.IsZero() {
			return t
		}
	}
	return time.Time{}
}

func formatDuration(d time.Duration) string {
	if d <= 0 {
		return "now"
	}
	hours := int(d.Hours())
	mins := int(d.Minutes()) % 60
	secs := int(d.Seconds()) % 60

	switch {
	case hours > 24:
		return fmt.Sprintf("%dd %dh", hours/24, hours%24)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, mins)
	case mins > 0:
		return fmt.Sprintf("%dm %ds", mins, secs)
	default:
		return fmt.Sprintf("%ds", secs)
	}
}
