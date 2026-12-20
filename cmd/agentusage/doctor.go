package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/daemon"
	"github.com/nurulislamz/agentusage/internal/detect"
	"github.com/nurulislamz/agentusage/internal/version"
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
			runDoctorDiagnostics(cmd.OutOrStdout(), verbose)
			return nil
		},
	}
	cmd.Flags().BoolVarP(&verbose, "verbose", "v", false, "include verbose diagnostic details")
	cmd.Flags().BoolVar(&detectFlag, "detect", false, "run detailed workstation tool and credential discovery")
	cmd.Flags().BoolVar(&showAll, "all", false, "include providers with no credentials in the detect report (used with --detect)")
	return cmd
}

func runDoctorDiagnostics(out io.Writer, verbose bool) {
	d := &doctorChecker{out: out}

	fmt.Fprintln(out, "agentUsage Doctor")
	fmt.Fprintln(out, strings.Repeat("-", 40))

	checkDoctorSystem(d)
	checkDoctorConfig(d)
	checkDoctorDaemon(d, verbose)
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
	ver := version.String()
	if strings.TrimSpace(ver) == "" {
		ver = "unknown"
	}
	d.ok("System: %s/%s (%s)", runtime.GOOS, runtime.GOARCH, ver)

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
			accountCount := len(cfg.Accounts)
			themeName := cfg.Theme
			if themeName == "" {
				themeName = "default"
			}
			d.ok("Config: %s (%d configured accounts, theme: %s, size: %d bytes)", cfgPath, accountCount, themeName, fi.Size())
		}
	} else if os.IsNotExist(err) {
		d.info("Config: %s (using auto-detected defaults)", cfgPath)
	} else {
		d.warn("Config: %s (%v)", cfgPath, err)
	}

	credPath := config.CredentialsPath()
	if fi, err := os.Stat(credPath); err == nil {
		mode := fi.Mode().Perm()
		if runtime.GOOS != "windows" && mode != 0o600 && mode != 0o400 {
			d.warn("Credentials permissions: %s has mode %#o (recommended: 0600)", credPath, mode)
		}
		creds, credErr := config.LoadCredentials()
		if credErr != nil {
			d.fail("Credentials: %s (unparseable: %v)", credPath, credErr)
		} else {
			keyCount := len(creds.Keys)
			sessCount := len(creds.Sessions)
			d.ok("Credentials: %s (%d API keys, %d browser sessions)", credPath, keyCount, sessCount)
		}
	} else if os.IsNotExist(err) {
		d.info("Credentials: %s (no manual keys stored)", credPath)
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

func checkDoctorDaemon(d *doctorChecker, _ bool) {
	socketPath := daemon.ResolveSocketPath()
	if strings.TrimSpace(socketPath) == "" {
		defaultSock, _ := config.DefaultSocketPath()
		socketPath = defaultSock
	}

	manager, err := daemon.NewServiceManager(socketPath)
	if err == nil && manager.IsSupported() {
		if manager.IsInstalled() {
			d.ok("Daemon Service: installed (%s)", manager.Kind)
		} else {
			d.info("Daemon Service: not installed (run 'agentusage daemon install')")
		}
	}

	client := daemon.NewClient(socketPath)
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()

	health, healthErr := client.HealthInfo(ctx)
	if healthErr == nil {
		ver := daemon.HealthVersion(health)
		d.ok("Daemon Runtime: active & healthy (version: %s, socket: %s)", ver, socketPath)
	} else {
		if manager.IsSupported() && manager.IsInstalled() {
			d.warn("Daemon Runtime: service installed but not responding (%v)", healthErr)
		} else {
			d.info("Daemon Runtime: not running (direct poll mode active)")
		}
	}

	snapsPath, err := config.DefaultSnapshotsPath()
	if err == nil {
		if fi, statErr := os.Stat(snapsPath); statErr == nil {
			store := daemon.NewSnapshotStore(snapsPath)
			snaps, loadErr := store.Load()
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
	detect.ApplyCredentials(&result)

	if len(result.Tools) > 0 {
		var toolNames []string
		for _, t := range result.Tools {
			toolNames = append(toolNames, t.Name)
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
		var provList []string
		for p := range provSet {
			provList = append(provList, p)
		}
		sort.Strings(provList)
		d.ok("Active Accounts (%d across %d providers): %s", len(result.Accounts), len(provList), strings.Join(provList, ", "))
	} else {
		d.warn("Active Accounts: no provider API keys or accounts detected")
	}
}

func formatFileSize(bytes int64) string {
	if bytes < 1024 {
		return fmt.Sprintf("%d B", bytes)
	} else if bytes < 1024*1024 {
		return fmt.Sprintf("%.1f KB", float64(bytes)/1024)
	}
	return fmt.Sprintf("%.1f MB", float64(bytes)/(1024*1024))
}
