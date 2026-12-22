package cmd

import (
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

type DoctorChecker struct {
	Out       io.Writer
	OKCount   int
	WarnCount int
	FailCount int
}

func (d *DoctorChecker) OK(format string, a ...any) {
	d.OKCount++
	fmt.Fprintf(d.Out, "[ OK ] "+format+"\n", a...)
}

func (d *DoctorChecker) Info(format string, a ...any) {
	fmt.Fprintf(d.Out, "[INFO] "+format+"\n", a...)
}

func (d *DoctorChecker) Warn(format string, a ...any) {
	d.WarnCount++
	fmt.Fprintf(d.Out, "[WARN] "+format+"\n", a...)
}

func (d *DoctorChecker) Fail(format string, a ...any) {
	d.FailCount++
	fmt.Fprintf(d.Out, "[FAIL] "+format+"\n", a...)
}

func NewDoctorCommand() *cobra.Command {
	var (
		verbose    bool
		detectFlag bool
		showAll    bool
	)
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Run comprehensive system and environment diagnostics",
		Long: `Run full health and diagnostic checks across agentUsage configuration,
daemon, snapshot store, and auto-detected tools.

Use --detect to run the detailed credential auto-detection report (read-only).`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if detectFlag {
				return runDetectReport(cmd.OutOrStdout(), showAll)
			}
			RunDoctorDiagnostics(cmd.OutOrStdout(), verbose)
			return nil
		},
	}
	cmd.Flags().BoolVarP(&verbose, "verbose", "v", false, "include verbose diagnostic details")
	cmd.Flags().BoolVar(&detectFlag, "detect", false, "run detailed workstation tool and credential discovery")
	cmd.Flags().BoolVar(&showAll, "all", false, "include providers with no credentials in the detect report (used with --detect)")
	return cmd
}

func RunDoctorDiagnostics(out io.Writer, verbose bool) {
	d := &DoctorChecker{Out: out}

	fmt.Fprintln(out, "agentUsage Doctor")
	fmt.Fprintln(out, strings.Repeat("-", 40))

	checkDoctorSystem(d)
	checkDoctorConfig(d)
	checkDoctorDaemon(d, verbose)
	checkDoctorTools(d)

	fmt.Fprintln(out)
	if d.FailCount == 0 && d.WarnCount == 0 {
		fmt.Fprintf(out, "Result: All systems healthy (%d checks passed).\n", d.OKCount)
	} else if d.FailCount == 0 {
		fmt.Fprintf(out, "Result: Healthy with %d warning(s) (%d passed).\n", d.WarnCount, d.OKCount)
	} else {
		fmt.Fprintf(out, "Result: Issues detected (%d failed, %d warning(s), %d passed).\n", d.FailCount, d.WarnCount, d.OKCount)
	}
}

func checkDoctorSystem(d *DoctorChecker) {
	ver := version.String()
	if strings.TrimSpace(ver) == "" {
		ver = "unknown"
	}
	d.OK("System: %s/%s (%s)", runtime.GOOS, runtime.GOARCH, ver)

	if exe, err := os.Executable(); err == nil {
		d.OK("Binary: %s", exe)
	}

	cterm := strings.ToLower(strings.TrimSpace(os.Getenv("COLORTERM")))
	term := strings.ToLower(strings.TrimSpace(os.Getenv("TERM")))
	if strings.Contains(cterm, "truecolor") || strings.Contains(cterm, "24bit") {
		d.OK("Terminal: truecolor supported (COLORTERM=%s)", cterm)
	} else if strings.Contains(term, "256") {
		d.Info("Terminal: 256-color mode (TERM=%s)", term)
	} else {
		d.Warn("Terminal: standard ANSI (COLORTERM unset, TERM=%s)", term)
	}
}

func checkDoctorConfig(d *DoctorChecker) {
	cfgPath := config.ConfigPath()
	if fi, err := os.Stat(cfgPath); err == nil {
		cfg, loadErr := config.Load()
		if loadErr != nil {
			d.Fail("Config: %s (unparseable: %v)", cfgPath, loadErr)
		} else {
			accountCount := len(cfg.Accounts)
			themeName := cfg.Theme
			if themeName == "" {
				themeName = "default"
			}
			d.OK("Config: %s (%d configured accounts, theme: %s, size: %d bytes)", cfgPath, accountCount, themeName, fi.Size())
		}
	} else if os.IsNotExist(err) {
		d.Info("Config: %s (using auto-detected defaults)", cfgPath)
	} else {
		d.Warn("Config: %s (%v)", cfgPath, err)
	}

	credPath := config.CredentialsPath()
	if fi, err := os.Stat(credPath); err == nil {
		mode := fi.Mode().Perm()
		if runtime.GOOS != "windows" && mode != 0o600 && mode != 0o400 {
			d.Warn("Credentials permissions: %s has mode %#o (recommended: 0600)", credPath, mode)
		}
		creds, credErr := config.LoadCredentials()
		if credErr != nil {
			d.Fail("Credentials: %s (unparseable: %v)", credPath, credErr)
		} else {
			keyCount := len(creds.Keys)
			sessCount := len(creds.Sessions)
			d.OK("Credentials: %s (%d API keys, %d browser sessions)", credPath, keyCount, sessCount)
		}
	} else if os.IsNotExist(err) {
		d.Info("Credentials: %s (no manual keys stored)", credPath)
	} else {
		d.Warn("Credentials: %s (%v)", credPath, err)
	}

	stateDir, err := config.DefaultStateDir()
	if err != nil {
		d.Fail("State directory: %v", err)
	} else if fi, err := os.Stat(stateDir); err == nil && fi.IsDir() {
		d.OK("State directory: %s", stateDir)
	} else {
		d.Info("State directory: %s (will be created automatically)", stateDir)
	}
}

func checkDoctorDaemon(d *DoctorChecker, _ bool) {
	socketPath := daemon.ResolveSocketPath()
	if strings.TrimSpace(socketPath) == "" {
		defaultSock, _ := config.DefaultSocketPath()
		socketPath = defaultSock
	}

	manager, err := daemon.NewServiceManager(socketPath)
	if err == nil && manager.IsSupported() {
		if manager.IsInstalled() {
			d.OK("Daemon Service: installed (%s)", manager.Kind)
		} else {
			d.Info("Daemon Service: not installed (run 'agentusage daemon install')")
		}
	}

	client := daemon.NewClient(socketPath)
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()

	health, healthErr := client.HealthInfo(ctx)
	if healthErr == nil {
		ver := daemon.HealthVersion(health)
		d.OK("Daemon Runtime: active & healthy (version: %s, socket: %s)", ver, socketPath)
	} else {
		if manager.IsSupported() && manager.IsInstalled() {
			d.Warn("Daemon Runtime: service installed but not responding (%v)", healthErr)
		} else {
			d.Info("Daemon Runtime: not running (direct poll mode active)")
		}
	}

	snapsPath, err := config.DefaultSnapshotsPath()
	if err == nil {
		if fi, statErr := os.Stat(snapsPath); statErr == nil {
			store := daemon.NewSnapshotStore(snapsPath)
			snaps, loadErr := store.Load()
			if loadErr != nil {
				d.Warn("Snapshots File: %s (unparseable: %v)", snapsPath, loadErr)
			} else {
				d.OK("Snapshots File: %s (%d accounts, %s)", snapsPath, len(snaps), FormatFileSize(fi.Size()))
			}
		} else if os.IsNotExist(statErr) {
			d.Info("Snapshots File: %s (will be created on first poll)", snapsPath)
		}
	}
}

func checkDoctorTools(d *DoctorChecker) {
	result := detect.AutoDetect()
	detect.ApplyCredentials(&result)

	if len(result.Tools) > 0 {
		var toolNames []string
		for _, t := range result.Tools {
			toolNames = append(toolNames, t.Name)
		}
		sort.Strings(toolNames)
		d.OK("Detected Tools (%d): %s", len(result.Tools), strings.Join(toolNames, ", "))
	} else {
		d.Info("Detected Tools: none found")
	}

	if len(result.Accounts) > 0 {
		provSet := make(map[string]struct{})
		for _, a := range result.Accounts {
			provSet[a.Provider] = struct{}{}
		}
		provList := slices.Sorted(maps.Keys(provSet))
		d.OK("Active Accounts (%d across %d providers): %s", len(result.Accounts), len(provList), strings.Join(provList, ", "))
	} else {
		d.Warn("Active Accounts: no provider API keys or accounts detected")
	}
}

func FormatFileSize(bytes int64) string {
	if bytes < 1024 {
		return fmt.Sprintf("%d B", bytes)
	} else if bytes < 1024*1024 {
		return fmt.Sprintf("%.1f KB", float64(bytes)/1024)
	}
	return fmt.Sprintf("%.1f MB", float64(bytes)/(1024*1024))
}

// runDetectReport runs the credential auto-detection pipeline and prints the report to out.
func runDetectReport(out io.Writer, showAll bool) error {
	result := detect.AutoDetect()
	detect.ApplyCredentials(&result)
	return printDetectReport(out, result, showAll)
}

func printDetectReport(out io.Writer, result detect.Result, showAll bool) error {
	fmt.Fprintln(out, "Tools detected:")
	if len(result.Tools) == 0 {
		fmt.Fprintln(out, "  (none)")
	} else {
		w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		for _, t := range result.Tools {
			fmt.Fprintf(w, "  %s\t%s\t%s\n", t.Name, t.Type, t.BinaryPath)
		}
		_ = w.Flush()
	}

	fmt.Fprintln(out)
	fmt.Fprintln(out, "Accounts detected:")
	if len(result.Accounts) == 0 {
		fmt.Fprintln(out, "  (none)")
	} else {
		sorted := append([]core.AccountConfig(nil), result.Accounts...)
		sort.Slice(sorted, func(i, j int) bool {
			if sorted[i].Provider != sorted[j].Provider {
				return sorted[i].Provider < sorted[j].Provider
			}
			return sorted[i].ID < sorted[j].ID
		})
		w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "  PROVIDER\tACCOUNT\tAUTH\tCREDENTIAL\tSOURCE")
		for _, a := range sorted {
			fmt.Fprintf(w, "  %s\t%s\t%s\t%s\t%s\n",
				a.Provider, a.ID, displayAuth(a), displayCredential(a), displaySource(a))
		}
		_ = w.Flush()
	}

	fmt.Fprintln(out)
	missing := providersWithoutAccount(result.Accounts)
	if len(missing) > 0 {
		fmt.Fprintln(out, "No credentials found for:")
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

func displayAuth(a core.AccountConfig) string {
	if a.Auth == "" {
		return "-"
	}
	return a.Auth
}

func displayCredential(a core.AccountConfig) string {
	if a.Token != "" {
		return detect.MaskKey(a.Token)
	}
	if a.APIKeyEnv != "" {
		if value := os.Getenv(a.APIKeyEnv); value != "" {
			return fmt.Sprintf("$%s=%s", a.APIKeyEnv, detect.MaskKey(value))
		}
		return fmt.Sprintf("$%s (unset)", a.APIKeyEnv)
	}
	return "-"
}

func displaySource(a core.AccountConfig) string {
	if v := a.Hint("credential_source", ""); v != "" {
		return v
	}
	if a.APIKeyEnv != "" {
		return "env"
	}
	return "-"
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
