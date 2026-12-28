package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTracef_And_DebugEnabled(t *testing.T) {
	_ = DebugEnabled()
	Tracef("trace message with arg %d", 123)
}

func TestAccountConfig_PathsAndHints(t *testing.T) {
	acct := AccountConfig{
		ID:       "test-account",
		Provider: "test-provider",
		ProviderPaths: map[string]string{
			"primary_path": "/path/provider",
		},
		RuntimeHints: map[string]string{
			"hint_path": "/path/hint",
			"custom":    "val",
		},
	}

	if got := acct.Path("primary_path", "/fallback"); got != "/path/provider" {
		t.Errorf("Path(primary_path) = %q, want /path/provider", got)
	}
	if got := acct.Path("hint_path", "/fallback"); got != "/path/hint" {
		t.Errorf("Path(hint_path) = %q, want /path/hint", got)
	}
	if got := acct.Path("missing_path", "/fallback"); got != "/fallback" {
		t.Errorf("Path(missing_path) = %q, want /fallback", got)
	}
	if got := acct.Path("missing_path", ""); got != "" {
		t.Errorf("Path(missing_path with empty fallback) = %q, want empty", got)
	}

	var nilAcct *AccountConfig
	nilAcct.SetPath("k", "v") // safe no-op

	acct2 := AccountConfig{}
	acct2.SetPath("", "val")
	acct2.SetPath("key", "")
	if len(acct2.ProviderPaths) != 0 {
		t.Errorf("expected empty ProviderPaths, got %+v", acct2.ProviderPaths)
	}
	acct2.SetPath("data_dir", "/var/data")
	if acct2.ProviderPaths["data_dir"] != "/var/data" {
		t.Errorf("SetPath failed, got %q", acct2.ProviderPaths["data_dir"])
	}

	if got := acct.Hint("custom", "fallback"); got != "val" {
		t.Errorf("Hint(custom) = %q, want val", got)
	}
	if got := acct.Hint("missing", "fallback"); got != "fallback" {
		t.Errorf("Hint(missing) = %q, want fallback", got)
	}
	nilAcct.SetHint("k", "v")
	acct2.SetHint("session_id", "s123")
	if acct2.RuntimeHints["session_id"] != "s123" {
		t.Errorf("SetHint failed, got %q", acct2.RuntimeHints["session_id"])
	}

	if got := (AccountConfig{}).PathMap(); got != nil {
		t.Errorf("empty PathMap() = %v, want nil", got)
	}
	if pm := acct.PathMap(); pm["primary_path"] != "/path/provider" {
		t.Errorf("PathMap() = %+v", pm)
	}
}

func TestMergeAccountsAndSnapshotHelpers(t *testing.T) {
	manual := []AccountConfig{
		{ID: "cursor-work", Provider: "cursor"},
		{ID: "shared-id", Provider: "manual-prov"},
	}
	autodetect := []AccountConfig{
		{ID: "shared-id", Provider: "auto-prov"},
		{ID: "codex-cli", Provider: "codex"},
	}
	merged := MergeAccounts(manual, autodetect)
	if len(merged) != 3 {
		t.Fatalf("MergeAccounts len = %d, want 3", len(merged))
	}
	if merged[0].ID != "cursor-work" || merged[1].ID != "shared-id" || merged[2].ID != "codex-cli" {
		t.Errorf("merged = %+v", merged)
	}

	snap := UsageSnapshot{}
	snap.SetAttribute("plan", "enterprise")
	snap.SetDiagnostic("rate_limit", "3000")
	if snap.Attributes["plan"] != "enterprise" || snap.Diagnostics["rate_limit"] != "3000" {
		t.Errorf("snap = %+v", snap)
	}
}

func TestFirstNonEmpty(t *testing.T) {
	if got := FirstNonEmpty("", "  ", " keep "); got != "keep" {
		t.Errorf("FirstNonEmpty = %q, want keep", got)
	}
	if got := FirstNonEmpty(); got != "" {
		t.Errorf("FirstNonEmpty() = %q, want empty", got)
	}
}

func TestFileExistsAndLockFile(t *testing.T) {
	dir := t.TempDir()
	if FileExists(dir) {
		t.Error("directory should not count as file")
	}
	f := filepath.Join(dir, "a.txt")
	if FileExists(f) {
		t.Error("missing file should not exist")
	}
	if err := os.WriteFile(f, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !FileExists(f) {
		t.Error("created file should exist")
	}

	unlock := LockFile(filepath.Join(dir, "test.lock"))
	unlock()
}

func TestIsTransientExecutable(t *testing.T) {
	for path, want := range map[string]bool{
		"":                           true,
		"  ":                         true,
		"/tmp/go-build1234/exe/main": true,
		"/home/user/.cache/go-build/e9/agentusage":  true,
		filepath.Join(os.TempDir(), "x/agentusage"): true,
		"/usr/local/bin/agentusage":                 false,
	} {
		if got := IsTransientExecutable(path); got != want {
			t.Errorf("IsTransientExecutable(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestEnsureUserLocalBinOnPATH(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/usr/bin")

	EnsureUserLocalBinOnPATH()
	dir := filepath.Join(home, ".local", "bin")
	path := os.Getenv("PATH")
	if !strings.HasPrefix(path, dir+string(os.PathListSeparator)) {
		t.Fatalf("PATH = %q, want prefix %q", path, dir)
	}

	EnsureUserLocalBinOnPATH()
	if strings.Count(os.Getenv("PATH"), dir) != 1 {
		t.Fatalf("PATH prepended more than once: %q", os.Getenv("PATH"))
	}
}

func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(path, []byte("new")); err != nil {
		t.Fatalf("WriteFileAtomic: %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "new" {
		t.Errorf("content = %q, want %q", got, "new")
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", info.Mode().Perm())
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("leftover files: %v", entries)
	}
	if err := WriteFileAtomic(filepath.Join(dir, "missing", "x.json"), nil); err == nil {
		t.Error("want an error when the directory does not exist")
	}
}
