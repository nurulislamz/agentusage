package core

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestTracef_And_DebugEnabled(t *testing.T) {
	_ = DebugEnabled()
	Tracef("trace message with arg %d", 123)
}

func TestSystemClock_Now(t *testing.T) {
	clock := SystemClock{}
	now := clock.Now()
	if now.IsZero() {
		t.Error("SystemClock.Now() returned zero time")
	}
}

func TestSortedCompactStrings_Cases(t *testing.T) {
	// 1. Nil / empty
	if got := SortedCompactStrings(nil); got != nil {
		t.Errorf("SortedCompactStrings(nil) = %v, want nil", got)
	}
	if got := SortedCompactStrings([]string{"", "  ", "\t"}); got != nil {
		t.Errorf("SortedCompactStrings(whitespace) = %v, want nil", got)
	}

	// 2. Deduplication and sorting
	input := []string{" beta ", "alpha", "beta", "  gamma  ", "alpha"}
	got := SortedCompactStrings(input)
	want := []string{"alpha", "beta", "gamma"}
	if len(got) != len(want) {
		t.Fatalf("SortedCompactStrings len = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestAccountConfig_PathsAndHints(t *testing.T) {
	acct := AccountConfig{
		ID:       "test-account",
		Provider: "test-provider",
		ProviderPaths: map[string]string{
			"primary_path": "/path/provider",
		},
		Paths: map[string]string{
			"legacy_path":  "/path/legacy",
			"primary_path": "/path/legacy_primary",
		},
		RuntimeHints: map[string]string{
			"hint_path": "/path/hint",
			"custom":    "val",
		},
	}

	// 1. Path priority: ProviderPaths > Paths > RuntimeHints > fallback
	if got := acct.Path("primary_path", "/fallback"); got != "/path/provider" {
		t.Errorf("Path(primary_path) = %q, want /path/provider", got)
	}
	if got := acct.Path("legacy_path", "/fallback"); got != "/path/legacy" {
		t.Errorf("Path(legacy_path) = %q, want /path/legacy", got)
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

	// 2. SetPath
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

	// 3. Hint and SetHint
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

	// 4. PathMap
	emptyAcct := AccountConfig{}
	if got := emptyAcct.PathMap(); got != nil {
		t.Errorf("emptyAcct.PathMap() = %v, want nil", got)
	}
	pm := acct.PathMap()
	if pm["primary_path"] != "/path/provider" || pm["legacy_path"] != "/path/legacy" {
		t.Errorf("PathMap() = %+v", pm)
	}
}

func TestAccountConfig_ResolveAPIKey(t *testing.T) {
	// 1. Direct APIKey
	acct1 := AccountConfig{APIKey: "sk-direct"}
	if key := acct1.ResolveAPIKey(); key != "sk-direct" {
		t.Errorf("ResolveAPIKey = %q, want sk-direct", key)
	}

	// 2. Direct Token
	acct2 := AccountConfig{Token: "token-direct"}
	if key := acct2.ResolveAPIKey(); key != "token-direct" {
		t.Errorf("ResolveAPIKey = %q, want token-direct", key)
	}

	// 3. APIKeyEnv
	t.Setenv("TEST_CORE_API_KEY_ENV", "sk-from-env")
	acct3 := AccountConfig{APIKeyEnv: "TEST_CORE_API_KEY_ENV"}
	if key := acct3.ResolveAPIKey(); key != "sk-from-env" {
		t.Errorf("ResolveAPIKey = %q, want sk-from-env", key)
	}

	// 4. Fallback when env not set
	acct4 := AccountConfig{APIKeyEnv: "NONEXISTENT_CORE_ENV_VAR"}
	_ = acct4.ResolveAPIKey()
}

func TestUsageSnapshot_NewAuthSnapshot_And_MergeAccounts(t *testing.T) {
	// 1. NewAuthSnapshot
	authSnap := NewAuthSnapshot("claude_code", "acc-1", "Claude Code auth required")
	if authSnap.ProviderID != "claude_code" || authSnap.Status != StatusAuth {
		t.Errorf("NewAuthSnapshot = %+v", authSnap)
	}

	// 2. MergeAccounts
	manual := []AccountConfig{
		{ID: "openrouter-work", Provider: "openrouter"},
		{ID: "shared-id", Provider: "manual-prov"},
	}
	autodetect := []AccountConfig{
		{ID: "shared-id", Provider: "auto-prov"},
		{ID: "ollama-local", Provider: "ollama"},
	}
	merged := MergeAccounts(manual, autodetect)
	if len(merged) != 3 {
		t.Fatalf("MergeAccounts len = %d, want 3", len(merged))
	}
	if merged[0].ID != "openrouter-work" || merged[1].ID != "shared-id" || merged[2].ID != "ollama-local" {
		t.Errorf("merged = %+v", merged)
	}

	// 3. SetAttribute and SetDiagnostic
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

func TestLogThrottleAllow(t *testing.T) {
	throttle := NewLogThrottle(4, time.Minute)
	now := time.Date(2026, 3, 9, 12, 0, 0, 0, time.UTC)

	if !throttle.Allow("read_model", 2*time.Second, now) {
		t.Fatal("first call should be allowed")
	}
	if throttle.Allow("read_model", 2*time.Second, now.Add(time.Second)) {
		t.Fatal("second call inside interval should be blocked")
	}
	if !throttle.Allow("read_model", 2*time.Second, now.Add(3*time.Second)) {
		t.Fatal("call after interval should be allowed")
	}
}

func TestLogThrottlePrunesOldestEntries(t *testing.T) {
	throttle := NewLogThrottle(2, time.Minute)
	base := time.Date(2026, 3, 9, 12, 0, 0, 0, time.UTC)

	if !throttle.Allow("a", 0, base) {
		t.Fatal("expected a")
	}
	if !throttle.Allow("b", 0, base.Add(time.Second)) {
		t.Fatal("expected b")
	}
	if !throttle.Allow("c", 0, base.Add(2*time.Second)) {
		t.Fatal("expected c")
	}
	if len(throttle.lastAt) != 2 {
		t.Fatalf("len(lastAt) = %d, want 2", len(throttle.lastAt))
	}
	if _, ok := throttle.lastAt["a"]; ok {
		t.Fatal("oldest entry should have been pruned")
	}
}

func TestUserLocalBinDir(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	got := UserLocalBinDir()
	want := filepath.Join(home, ".local", "bin")
	if got != want {
		t.Fatalf("UserLocalBinDir() = %q, want %q", got, want)
	}
}

func TestPrependUserLocalBin_PrependsOnce(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	dir := filepath.Join(home, ".local", "bin")

	got, ok := prependUserLocalBin("/usr/bin")
	if !ok {
		t.Fatal("expected PATH to change")
	}
	want := dir + string(os.PathListSeparator) + "/usr/bin"
	if got != want {
		t.Fatalf("prependUserLocalBin() = %q, want %q", got, want)
	}

	again, ok := prependUserLocalBin(got)
	if ok {
		t.Fatal("second prepend should be a no-op")
	}
	if again != got {
		t.Fatalf("second prependUserLocalBin() = %q, want %q", again, got)
	}
}

func TestEnsureUserLocalBinOnPATH(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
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

func setHome(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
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
	if info, _ := os.Stat(path); runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", info.Mode().Perm())
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("leftover files: %v", entries)
	}
	if err := WriteFileAtomic(filepath.Join(dir, "missing", "x.json"), nil); err == nil {
		t.Error("want an error when the directory does not exist")
	}
}
