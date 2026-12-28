package cmd

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/engine"
	"github.com/nurulislamz/agentusage/internal/providers"
	"github.com/nurulislamz/agentusage/internal/view"
)

type listItem struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	Auth     string `json:"auth"`
	Status   string `json:"status"`
	BoxName  string `json:"box_name,omitempty"`
	Source   string `json:"source,omitempty"`
}

func newListCommand() *cobra.Command {
	var format string
	var asJSON, onlyIDs bool
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List available provider accounts and box IDs",
		Long: `List all detected and configured accounts and boxes across all providers.

Returns the ID for each account, which can be passed to 'agentusage get <id>' (or 'agu get <id>')
to query usage and rate limits.

By default, prints a table in a terminal and JSON when piped. Use --json or -q for scripting.`,
		Example: "  agentusage list\n  agentusage list --json\n  agu list -q",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, _ := config.Load() // or else the defaults
			items := []listItem{}
			for _, a := range byProvider(providers.Accounts(cfg)) {
				items = append(items, listItem{a.ID, a.Provider, cmp.Or(a.Auth, "local"), providers.AccountStatus(a), a.Box, claudeSource(a)})
			}
			out := cmd.OutOrStdout()
			format = strings.ToLower(strings.TrimSpace(format))
			switch {
			case asJSON, format == "" && !onlyIDs && !onTerminal(out):
				format = "json"
			case onlyIDs:
				format = "ids"
			}
			switch format {
			case "json":
				return writeJSON(out, items)
			case "ids", "quiet":
				for _, it := range items {
					fmt.Fprintln(out, it.ID)
				}
				return nil
			case "table", "":
				w := newTable(out)
				fmt.Fprintln(w, "ID\tPROVIDER\tAUTH\tSTATUS")
				for _, it := range items {
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", it.ID, it.Provider, it.Auth, it.Status)
				}
				return w.Flush()
			}
			return fmt.Errorf("unknown format %q (supported: table, json, ids)", format)
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&format, "format", "", "output format: table, json, or ids (default: auto)")
	fl.BoolVar(&asJSON, "json", false, "output as JSON (alias for --format=json)")
	fl.BoolVarP(&onlyIDs, "quiet", "q", false, "print only account IDs, one per line")
	return cmd
}

func byProvider(accounts []core.AccountConfig) []core.AccountConfig {
	return slices.SortedFunc(slices.Values(accounts), func(a, b core.AccountConfig) int {
		return cmp.Or(strings.Compare(a.Provider, b.Provider), strings.Compare(a.ID, b.ID))
	})
}

// claudeSource says where a Claude account's own sign-in is.
func claudeSource(a core.AccountConfig) string {
	if a.Provider != "claude_code" || a.AuthFile == "" {
		return ""
	}
	return "file:" + a.AuthFile
}

// reading is one quota window in the output of get.
type reading struct {
	Limit     float64   `json:"limit"`
	Used      float64   `json:"used"`
	Remaining float64   `json:"remaining"`
	Unit      string    `json:"unit"`
	Window    string    `json:"window"`
	ResetsAt  time.Time `json:"resets_at,omitzero"`
	ResetsIn  string    `json:"resets_in,omitempty"`
}

type getResult struct {
	ID       string             `json:"id"`
	Provider string             `json:"provider"`
	Status   string             `json:"status"`
	Window   string             `json:"window"`
	*reading                    // the one that matters most, if any
	Pools    map[string]reading `json:"pools,omitempty"`
	Message  string             `json:"message,omitempty"`
}

func newGetCommand() *cobra.Command {
	var window, format string
	var plain bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "get <id>",
		Short: "Get the usage left and limits for a box or account (5h limit by default)",
		Long: `Retrieve the current quota and usage left for a specified box or account ID.

Defaults to the 5-hour usage limit window.
Output is formatted as JSON by default for seamless AI deserialization and scripting.
Pass --plain to get just the remaining percentage (e.g. '85%') for shell prompts or tmux.`,
		Example: `  agentusage get antigravity-nurulz
  agu get nurulz
  agu get antigravity-nurulz --plain
  agu get antigravity-nurulz --window weekly
  agu get antigravity-nurulz --format table`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, _ := config.Load() // or else the defaults
			acct, ok := findAccount(providers.Accounts(cfg), args[0])
			if !ok {
				return fmt.Errorf("unknown account or box %q; run 'agentusage list' (or 'agu list') to see available IDs", args[0])
			}
			if timeout <= 0 {
				timeout = 10 * time.Second
			}
			ctx, stop := untilSignal()
			defer stop()
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			eng := engine.New(config.SnapshotsPath(), cfg.Interval())
			defer eng.Close()
			if eng.Poll(ctx, acct.ID, true); ctx.Err() != nil {
				return fmt.Errorf("fetch usage for %s (%s): %w", acct.ID, acct.Provider, ctx.Err())
			}
			snaps := eng.Snapshots(cfg)
			i := slices.IndexFunc(snaps, func(s core.UsageSnapshot) bool { return s.AccountID == acct.ID })
			res, out := newGetResult(snaps[i], window), cmd.OutOrStdout()
			if plain {
				format = "plain"
			}
			switch strings.ToLower(strings.TrimSpace(format)) {
			case "json", "":
				return writeJSON(out, res)
			case "plain":
				if res.reading == nil {
					fmt.Fprintln(out, cmp.Or(res.Message, "unknown"))
				} else {
					fmt.Fprintf(out, "%.0f%s\n", res.Remaining, res.Unit)
				}
				return nil
			case "table":
				w := newTable(out)
				fmt.Fprintf(w, "Account ID:\t%s\nProvider:\t%s\nStatus:\t%s\nWindow:\t%s\n", res.ID, res.Provider, res.Status, res.Window)
				if res.reading != nil {
					fmt.Fprintf(w, "Remaining:\t%.1f%s\nUsed:\t%.1f%s\n", res.Remaining, res.Unit, res.Used, res.Unit)
					if res.ResetsIn != "" {
						fmt.Fprintf(w, "Resets In:\t%s\n", res.ResetsIn)
					}
				}
				if len(res.Pools) > 0 {
					fmt.Fprintln(w, "\nPools:")
				}
				for _, name := range slices.Sorted(maps.Keys(res.Pools)) {
					p := res.Pools[name]
					fmt.Fprintf(w, "  %s:\t%.1f%s remaining\t(resets in %s)\n", name, p.Remaining, p.Unit, cmp.Or(p.ResetsIn, "unknown"))
				}
				return w.Flush()
			}
			return fmt.Errorf("unknown format %q (supported: json, plain, table)", format)
		},
	}
	fl := cmd.Flags()
	fl.StringVarP(&window, "window", "w", "5h", "usage window: 5h (default), weekly, session, or all")
	fl.StringVar(&format, "format", "json", "output format: json (default), plain, or table")
	fl.BoolVarP(&plain, "plain", "p", false, "output remaining percentage only (e.g. 85%)")
	fl.DurationVar(&timeout, "timeout", 10*time.Second, "fetch timeout")
	return cmd
}

// findAccount finds an account by its ID, or by the name of its box with or
// without a provider: "antigravity-work", "agy-work", "cursor/work", "work".
// The start of an ID will do when it fits only one.
func findAccount(accounts []core.AccountConfig, name string) (core.AccountConfig, bool) {
	clean := func(s string) string {
		return strings.NewReplacer("/", "-", ":", "-").Replace(strings.ToLower(strings.TrimSpace(s)))
	}
	if name = clean(name); name == "" {
		return core.AccountConfig{}, false
	}
	for _, id := range []func(provider string) string{
		func(string) string { return name },
		func(string) string { return "antigravity-" + strings.TrimPrefix(name, "agy-") },
		func(provider string) string { return clean(provider) + "-" + name },
	} {
		if i := slices.IndexFunc(accounts, func(a core.AccountConfig) bool { return clean(a.ID) == id(a.Provider) }); i >= 0 {
			return accounts[i], true
		}
	}
	matches := slices.DeleteFunc(slices.Clone(accounts), func(a core.AccountConfig) bool { return !strings.HasPrefix(clean(a.ID), name) })
	if len(matches) != 1 {
		return core.AccountConfig{}, false
	}
	return matches[0], true
}

// newGetResult picks the quotas of a window: "5h", "weekly", "all", or any part
// of a quota's name.
func newGetResult(snap core.UsageSnapshot, window string) getResult {
	window = cmp.Or(strings.ToLower(strings.TrimSpace(window)), "5h")
	res := getResult{ID: snap.AccountID, Provider: snap.ProviderID, Status: string(snap.Status), Window: window, Message: snap.Message, Pools: map[string]reading{}}
	read := func(key string) reading {
		m := snap.Metrics[key]
		r := reading{Limit: m.Limit, Used: m.Used, Remaining: m.Left(), Unit: m.Unit, Window: m.Window, ResetsAt: snap.Resets[key]}
		if !r.ResetsAt.IsZero() {
			r.ResetsIn = view.FormatDuration(time.Until(r.ResetsAt))
		}
		return r
	}
	if window = cmp.Or(map[string]string{"session": "5h", "weekly": "7d"}[window], window); window == "all" {
		window = ""
	}
	for key, m := range snap.Metrics {
		if window == "" || m.Window == window || strings.Contains(key, window) {
			res.Pools[strings.TrimPrefix(key, "quota_")] = read(key)
		}
	}
	if len(res.Pools) == 0 {
		if _, ok := snap.Metrics["quota"]; ok { // the overall one
			r := read("quota")
			res.reading, res.Window = &r, "quota"
		}
		return res
	}
	// The plan as a whole matters most, and else the percentage that is lowest.
	rank := func(name string) int {
		if name == "plan_percent_used" {
			return 0
		} else if res.Pools[name].Unit == "%" {
			return 1
		}
		return 2
	}
	best := res.Pools[slices.MinFunc(slices.Sorted(maps.Keys(res.Pools)), func(a, b string) int {
		return cmp.Or(rank(a)-rank(b), cmp.Compare(res.Pools[a].Remaining, res.Pools[b].Remaining))
	})]
	res.reading = &best
	return res
}
