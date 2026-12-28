package cmd

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"runtime"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/daemon"
	"github.com/nurulislamz/agentusage/internal/detect"
	"github.com/nurulislamz/agentusage/internal/providers"
	"github.com/nurulislamz/agentusage/internal/version"
	"github.com/spf13/cobra"
)

type doctorChecker struct {
	out       io.Writer
	okCount   int
	warnCount int
	failCount int
}

func (d *doctorChecker) ok(format string, a ...any) {
	d.okCount++
	fmt.Fprintf(d.out, "[ OK ] "+format+"\n", a...)
}

func (d *doctorChecker) info(format string, a ...any) {
	fmt.Fprintf(d.out, "[INFO] "+format+"\n", a...)
}

func (d *doctorChecker) warn(format string, a ...any) {
	d.warnCount++
	fmt.Fprintf(d.out, "[WARN] "+format+"\n", a...)
}

func (d *doctorChecker) fail(format string, a ...any) {
	d.failCount++
	fmt.Fprintf(d.out, "[FAIL] "+format+"\n", a...)
}

func newDoctorCommand() *cobra.Command {
	var (
		detectFlag bool
		showAll    bool
	)
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Run comprehensive system and environment diagnostics",
		Long: `Run full health and diagnostic checks across agentUsage configuration,
daemon, snapshot store, and auto-detected tools.

Use --detect to run the detailed tool and account auto-detection report (read-only).`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if detectFlag {
				return printDetectReport(cmd.OutOrStdout(), detect.AutoDetect(), showAll)
			}
			runDoctorDiagnostics(cmd.OutOrStdout())
			return nil
		},
	}
	cmd.Flags().BoolVar(&detectFlag, "detect", false, "run detailed workstation tool and account discovery")
	cmd.Flags().BoolVar(&showAll, "all", false, "include providers with no detected accounts in the detect report (used with --detect)")
	return cmd
}

func runDoctorDiagnostics(out io.Writer) {
	d := &doctorChecker{out: out}

	fmt.Fprintln(out, "agentUsage Doctor")
	fmt.Fprintln(out, strings.Repeat("-", 40))

	checkDoctorSystem(d)
	checkDoctorConfig(d)
	checkDoctorDaemon(d)
	checkDoctorTools(d)

	fmt.Fprintln(out)
	if d.failCount == 0 && d.warnCount == 0 {
		fmt.Fprintf(out, "Result: All systems healthy (%d checks passed).\n", d.okCount)
	} else if d.failCount == 0 {
		fmt.Fprintf(out, "Result: Healthy with %d warning(s) (%d passed).\n", d.warnCount, d.okCount)
	} else {
		fmt.Fprintf(out, "Result: Issues detected (%d failed, %d warning(s), %d passed).\n", d.failCount, d.warnCount, d.okCount)
	}
}

func checkDoctorSystem(d *doctorChecker) {
	d.ok("System: %s/%s (%s)", runtime.GOOS, runtime.GOARCH, cmp.Or(strings.TrimSpace(version.String()), "unknown"))

	if exe, err := os.Executable(); err == nil {
		d.ok("Binary: %s", exe)
	}

	cterm := strings.ToLower(strings.TrimSpace(os.Getenv("COLORTERM")))
	term := strings.ToLower(strings.TrimSpace(os.Getenv("TERM")))
	if strings.Contains(cterm, "truecolor") || strings.Contains(cterm, "24bit") {
		d.ok("Terminal: truecolor supported (COLORTERM=%s)", cterm)
	} else if strings.Contains(term, "256") {
		d.info("Terminal: 256-color mode (TERM=%s)", term)
	} else {
		d.warn("Terminal: standard ANSI (COLORTERM unset, TERM=%s)", term)
	}
}

func checkDoctorConfig(d *doctorChecker) {
	cfgPath := config.ConfigPath()
	if fi, err := os.Stat(cfgPath); err == nil {
		cfg, loadErr := config.Load()
		if loadErr != nil {
			d.fail("Config: %s (unparseable: %v)", cfgPath, loadErr)
		} else {
			d.ok("Config: %s (%d configured accounts, theme: %s, size: %d bytes)",
				cfgPath, len(cfg.Accounts), cmp.Or(cfg.Theme, "default"), fi.Size())
		}
	} else if os.IsNotExist(err) {
		d.info("Config: %s (using auto-detected defaults)", cfgPath)
	} else {
		d.warn("Config: %s (%v)", cfgPath, err)
	}

	credPath := config.CredentialsPath()
	if fi, err := os.Stat(credPath); err == nil {
		mode := fi.Mode().Perm()
		if mode != 0o600 && mode != 0o400 {
			d.warn("Credentials permissions: %s has mode %#o (recommended: 0600)", credPath, mode)
		}
		creds, credErr := config.LoadCredentials()
		if credErr != nil {
			d.fail("Credentials: %s (unparseable: %v)", credPath, credErr)
		} else {
			d.ok("Credentials: %s (%d OAuth tokens)", credPath, len(creds.OAuth))
		}
	} else if os.IsNotExist(err) {
		d.info("Credentials: %s (no stored sign-ins)", credPath)
	} else {
		d.warn("Credentials: %s (%v)", credPath, err)
	}

	stateDir, err := config.DefaultStateDir()
	if err != nil {
		d.fail("State directory: %v", err)
	} else if fi, err := os.Stat(stateDir); err == nil && fi.IsDir() {
		d.ok("State directory: %s", stateDir)
	} else {
		d.info("State directory: %s (will be created automatically)", stateDir)
	}
}

func checkDoctorDaemon(d *doctorChecker) {
	socketPath := daemon.ResolveSocketPath()

	manager, err := daemon.NewServiceManager(socketPath)
	if err == nil {
		if manager.IsInstalled() {
			d.ok("Daemon Service: installed (systemd)")
		} else {
			d.info("Daemon Service: not installed (run 'agentusage daemon install')")
		}
	}

	client := daemon.NewClient(socketPath)
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()

	health, healthErr := client.HealthInfo(ctx)
	if healthErr == nil {
		d.ok("Daemon Runtime: active & healthy (version: %s, socket: %s)", daemon.HealthVersion(health), socketPath)
	} else if manager.IsInstalled() {
		d.warn("Daemon Runtime: service installed but not responding (%v)", healthErr)
	} else {
		d.info("Daemon Runtime: not running (direct poll mode active)")
	}

	snapsPath, err := config.DefaultSnapshotsPath()
	if err == nil {
		if fi, statErr := os.Stat(snapsPath); statErr == nil {
			snaps, loadErr := daemon.LoadSnapshots(snapsPath)
			if loadErr != nil {
				d.warn("Snapshots File: %s (unparseable: %v)", snapsPath, loadErr)
			} else {
				d.ok("Snapshots File: %s (%d accounts, %s)", snapsPath, len(snaps), formatFileSize(fi.Size()))
			}
		} else if os.IsNotExist(statErr) {
			d.info("Snapshots File: %s (will be created on first poll)", snapsPath)
		}
	}
}

func checkDoctorTools(d *doctorChecker) {
	result := detect.AutoDetect()

	if len(result.Tools) > 0 {
		toolNames := make([]string, len(result.Tools))
		for i, t := range result.Tools {
			toolNames[i] = t.Name
		}
		sort.Strings(toolNames)
		d.ok("Detected Tools (%d): %s", len(result.Tools), strings.Join(toolNames, ", "))
	} else {
		d.info("Detected Tools: none found")
	}

	if len(result.Accounts) > 0 {
		provSet := make(map[string]struct{})
		for _, a := range result.Accounts {
			provSet[a.Provider] = struct{}{}
		}
		provList := slices.Sorted(maps.Keys(provSet))
		d.ok("Active Accounts (%d across %d providers): %s", len(result.Accounts), len(provList), strings.Join(provList, ", "))
	} else {
		d.warn("Active Accounts: no provider accounts detected")
	}
}

func formatFileSize(bytes int64) string {
	switch {
	case bytes < 1024:
		return fmt.Sprintf("%d B", bytes)
	case bytes < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(bytes)/1024)
	default:
		return fmt.Sprintf("%.1f MB", float64(bytes)/(1024*1024))
	}
}

func printDetectReport(out io.Writer, result detect.Result, showAll bool) error {
	fmt.Fprintln(out, "Tools detected:")
	if len(result.Tools) == 0 {
		fmt.Fprintln(out, "  (none)")
	} else {
		w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		for _, t := range result.Tools {
			fmt.Fprintf(w, "  %s\t%s\n", t.Name, t.BinaryPath)
		}
		_ = w.Flush()
	}

	fmt.Fprintln(out)
	fmt.Fprintln(out, "Accounts detected:")
	if len(result.Accounts) == 0 {
		fmt.Fprintln(out, "  (none)")
	} else {
		sorted := slices.Clone(result.Accounts)
		sort.Slice(sorted, func(i, j int) bool {
			if sorted[i].Provider != sorted[j].Provider {
				return sorted[i].Provider < sorted[j].Provider
			}
			return sorted[i].ID < sorted[j].ID
		})
		w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "  PROVIDER\tACCOUNT\tAUTH\tSOURCE")
		for _, a := range sorted {
			fmt.Fprintf(w, "  %s\t%s\t%s\t%s\n",
				a.Provider, a.ID, cmp.Or(a.Auth, "-"), cmp.Or(a.Hint("credential_source", ""), a.Hint("auth_file", ""), a.Path("config_dir", ""), "-"))
		}
		_ = w.Flush()
	}

	fmt.Fprintln(out)
	missing := providersWithoutAccount(result.Accounts)
	if len(missing) > 0 {
		fmt.Fprintln(out, "No accounts found for:")
		for _, p := range missing {
			fmt.Fprintf(out, "  - %s\n", p)
		}
	} else {
		fmt.Fprintln(out, "Every registered provider has at least one account.")
	}

	if showAll {
		fmt.Fprintln(out)
		fmt.Fprintln(out, "All registered providers:")
		for _, p := range providers.AllProviders() {
			fmt.Fprintf(out, "  - %s\n", p.ID())
		}
	}
	return nil
}

func providersWithoutAccount(accounts []core.AccountConfig) []string {
	have := make(map[string]struct{}, len(accounts))
	for _, a := range accounts {
		have[a.Provider] = struct{}{}
	}
	var missing []string
	for _, p := range providers.AllProviders() {
		if _, ok := have[p.ID()]; !ok {
			missing = append(missing, p.ID())
		}
	}
	sort.Strings(missing)
	return missing
}
