package main

import (
	"fmt"
	"io"
	"os"
	"sort"
	"text/tabwriter"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/detect"
	"github.com/nurulislamz/agentusage/internal/providers"
)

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
