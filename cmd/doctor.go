package cmd

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"runtime"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers"
)

func newDoctorCommand() *cobra.Command {
	var detect, all bool
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Run comprehensive system and environment diagnostics",
		Long: `Run full health and diagnostic checks across agentUsage configuration,
daemon, snapshot store, and auto-detected tools.

Use --detect to run the detailed tool and account auto-detection report (read-only).`,
		Run: func(cmd *cobra.Command, _ []string) {
			if detect {
				printDetected(cmd.OutOrStdout(), all)
			} else {
				runDoctor(cmd.OutOrStdout())
			}
		},
	}
	cmd.Flags().BoolVar(&detect, "detect", false, "run detailed workstation tool and account discovery")
	cmd.Flags().BoolVar(&all, "all", false, "include providers with no detected accounts in the detect report (used with --detect)")
	return cmd
}

func runDoctor(out io.Writer) {
	const ok, info, warn, fail = " OK ", "INFO", "WARN", "FAIL"
	count := map[string]int{}
	say := func(level, text string) {
		count[level]++
		fmt.Fprintf(out, "[%s] %s\n", level, text)
	}
	// file reports on a file by what reading it gave.
	file := func(name, path, missing, contents string, err error) {
		stat, statErr := os.Stat(path)
		if os.IsNotExist(statErr) {
			say(info, fmt.Sprintf("%s: %s (%s)", name, path, missing))
		} else if err = cmp.Or(statErr, err); err != nil {
			say(fail, fmt.Sprintf("%s: %s (%v)", name, path, err))
		} else {
			say(ok, fmt.Sprintf("%s: %s (%s, %.1f KB)", name, path, contents, float64(stat.Size())/1024))
		}
	}

	fmt.Fprintf(out, "agentUsage Doctor\n%s\n", strings.Repeat("-", 40))
	say(ok, fmt.Sprintf("System: %s/%s (%s (%s) built %s)", runtime.GOOS, runtime.GOARCH, Version, CommitHash, BuildDate))
	if exe, err := os.Executable(); err == nil {
		say(ok, "Binary: "+exe)
	}
	if color, term := strings.ToLower(os.Getenv("COLORTERM")), os.Getenv("TERM"); strings.Contains(color, "truecolor") || strings.Contains(color, "24bit") {
		say(ok, "Terminal: truecolor supported (COLORTERM="+color+")")
	} else if strings.Contains(term, "256") {
		say(info, "Terminal: 256-color mode (TERM="+term+")")
	} else {
		say(warn, "Terminal: standard ANSI (COLORTERM unset, TERM="+term+")")
	}

	cfg, err := config.Load()
	file("Config", config.Path(), "using auto-detected defaults", fmt.Sprintf("%d configured accounts, theme: %s", len(cfg.Accounts), cfg.Theme), err)
	creds, err := config.LoadCredentials()
	file("Credentials", config.CredentialsPath(), "no stored sign-ins", fmt.Sprintf("%d OAuth tokens", len(creds.OAuth)), err)
	if stat, err := os.Stat(config.CredentialsPath()); err == nil && stat.Mode().Perm()&0o077 != 0 {
		say(warn, fmt.Sprintf("Credentials permissions: %s has mode %#o (recommended: 0600)", config.CredentialsPath(), stat.Mode().Perm()))
	}

	installed := core.FileExists(unitPath())
	if installed {
		say(ok, "Daemon Service: installed (systemd)")
	} else {
		say(info, "Daemon Service: not installed (run 'agentusage daemon install')")
	}
	if pid, version := runningPID("daemon"); pid > 0 {
		say(ok, fmt.Sprintf("Daemon Runtime: active (pid: %d, version: %s)", pid, version))
	} else if installed {
		say(warn, "Daemon Runtime: service installed but not running (see 'agentusage daemon status --details')")
	} else {
		say(info, "Daemon Runtime: not running (open dashboards poll by themselves)")
	}
	var saved struct{ Snapshots map[string]json.RawMessage }
	data, err := os.ReadFile(config.SnapshotsPath())
	if err == nil {
		err = json.Unmarshal(data, &saved)
	}
	file("Snapshots File", config.SnapshotsPath(), "will be created on first poll", fmt.Sprintf("%d accounts", len(saved.Snapshots)), err)

	tools, accounts := providers.Detect()
	names, ids := map[string]bool{}, map[string]bool{}
	for _, t := range tools {
		names[t.Name] = true
	}
	for _, a := range accounts {
		ids[a.Provider] = true
	}
	list := func(set map[string]bool) string { return strings.Join(slices.Sorted(maps.Keys(set)), ", ") }
	if len(tools) > 0 {
		say(ok, fmt.Sprintf("Detected Tools (%d): %s", len(tools), list(names)))
	} else {
		say(info, "Detected Tools: none found")
	}
	if len(accounts) > 0 {
		say(ok, fmt.Sprintf("Active Accounts (%d across %d providers): %s", len(accounts), len(ids), list(ids)))
	} else {
		say(warn, "Active Accounts: no provider accounts detected")
	}

	switch {
	case count[fail] > 0:
		fmt.Fprintf(out, "\nResult: Issues detected (%d failed, %d warning(s), %d passed).\n", count[fail], count[warn], count[ok])
	case count[warn] > 0:
		fmt.Fprintf(out, "\nResult: Healthy with %d warning(s) (%d passed).\n", count[warn], count[ok])
	default:
		fmt.Fprintf(out, "\nResult: All systems healthy (%d checks passed).\n", count[ok])
	}
}

func printDetected(out io.Writer, all bool) {
	tools, accounts := providers.Detect()
	w := newTable(out)
	fmt.Fprintln(out, "Tools detected:")
	for _, t := range tools {
		fmt.Fprintf(w, "  %s\t%s\n", t.Name, t.Path)
	}
	if len(tools) == 0 {
		fmt.Fprintln(w, "  (none)")
	}
	_ = w.Flush()

	fmt.Fprintln(out, "\nAccounts detected:")
	if len(accounts) > 0 {
		fmt.Fprintln(w, "  PROVIDER\tACCOUNT\tAUTH\tSOURCE")
	} else {
		fmt.Fprintln(w, "  (none)")
	}
	missing := map[string]bool{}
	for _, p := range providers.All {
		missing[p.ID] = true
	}
	for _, a := range byProvider(accounts) {
		delete(missing, a.Provider)
		fmt.Fprintf(w, "  %s\t%s\t%s\t%s\n", a.Provider, a.ID, cmp.Or(a.Auth, "-"), cmp.Or(claudeSource(a), a.AuthFile, a.ConfigDir, "-"))
	}
	_ = w.Flush()

	if len(missing) > 0 {
		fmt.Fprintln(out, "\nNo accounts found for:")
		for _, id := range slices.Sorted(maps.Keys(missing)) {
			fmt.Fprintf(out, "  - %s\n", id)
		}
	} else {
		fmt.Fprintln(out, "\nEvery registered provider has at least one account.")
	}
	if all {
		fmt.Fprintln(out, "\nAll registered providers:")
		for _, p := range providers.All {
			fmt.Fprintf(out, "  - %s\n", p.ID)
		}
	}
}
