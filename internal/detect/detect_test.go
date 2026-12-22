package detect

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nurulislamz/agentusage/internal/core"
)

func TestAutoDetect_Runs(t *testing.T) {
	// Smoke test: AutoDetect must complete without panic regardless of what
	// the host machine has installed. We can't assert specific accounts
	// because the test runs against the real workstation, but we can assert
	// the contract: every returned account has a non-empty ID and Provider.
	result := AutoDetect()

	for i, acct := range result.Accounts {
		if acct.ID == "" {
			t.Errorf("Accounts[%d] has empty ID: %+v", i, acct)
		}
		if acct.Provider == "" {
			t.Errorf("Accounts[%d] has empty Provider: %+v", i, acct)
		}
	}
	for i, tool := range result.Tools {
		if tool.Name == "" {
			t.Errorf("Tools[%d] has empty Name: %+v", i, tool)
		}
	}
}

// TestAutoDetect_PrecedenceShellRCWinsWhenEnvUnset verifies the boot scenario
// the user cares about: a key exported only in ~/.zshrc still surfaces when
// the running process didn't inherit a set OPENCODE_API_KEY (e.g. agentusage
// launched from Spotlight/Dock).
func TestAutoDetect_PrecedenceShellRCWinsWhenEnvUnset(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, ".zshrc"),
		[]byte("export OPENCODE_API_KEY=sk-from-zshrc-precedence-12345\n"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	setHome(t, home)
	t.Setenv("PATH", "")
	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", "")
	for _, m := range envKeyMapping {
		t.Setenv(m.EnvVar, "")
	}

	result := AutoDetect()

	var found bool
	for _, a := range result.Accounts {
		if a.Provider == "opencode" && a.Token == "sk-from-zshrc-precedence-12345" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected opencode account from ~/.zshrc to surface via AutoDetect, got %+v", result.Accounts)
	}
}

// TestAutoDetect_PrecedenceEnvVarBeatsAllFiles asserts an env var set in the
// process beats a different value in a shell rc.
func TestAutoDetect_PrecedenceEnvVarBeatsAllFiles(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, ".zshrc"),
		[]byte("export OPENCODE_API_KEY=sk-from-zshrc\n"), 0o600); err != nil {
		t.Fatalf("write zshrc: %v", err)
	}
	setHome(t, home)
	t.Setenv("PATH", "")
	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", "")
	t.Setenv("OPENCODE_API_KEY", "sk-from-process-env-12345")

	result := AutoDetect()

	for _, a := range result.Accounts {
		if a.Provider != "opencode" {
			continue
		}
		// detectEnvKeys registers the account with no Token (env var resolved
		// at fetch time via APIKeyEnv). Token may be empty here — what
		// matters is that the file-based shadows did NOT overwrite it.
		if a.Token != "" && a.Token != "sk-from-process-env-12345" {
			t.Errorf("openai Token = %q (file value leaked); env var must win", a.Token)
		}
	}
}

func TestDetectEnvKeys_FindsSetKey(t *testing.T) {
	t.Setenv("OPENCODE_API_KEY", "sk-test1234567890abcdef")

	var result Result
	detectEnvKeys(&result)

	found := false
	for _, acct := range result.Accounts {
		if acct.Provider == "opencode" && acct.APIKeyEnv == "OPENCODE_API_KEY" && acct.ID == "opencode" {
			found = true
			break
		}
	}
	if !found {
		t.Error("Expected OPENCODE_API_KEY to be detected")
	}
}

func TestDetectEnvKeys_FindsZenKeys(t *testing.T) {
	t.Setenv("ZEN_API_KEY", "zen-test-key-123456")

	var result Result
	detectEnvKeys(&result)

	found := false
	for _, acct := range result.Accounts {
		if acct.Provider == "opencode" && acct.APIKeyEnv == "ZEN_API_KEY" && acct.ID == "opencode" {
			found = true
			break
		}
	}
	if !found {
		t.Error("Expected ZEN_API_KEY to be detected")
	}
}

func TestDetectEnvKeys_FindsOpenCodeKey(t *testing.T) {
	t.Setenv("OPENCODE_API_KEY", "opencode-test-key-123456")

	var result Result
	detectEnvKeys(&result)

	found := false
	for _, acct := range result.Accounts {
		if acct.Provider == "opencode" && acct.APIKeyEnv == "OPENCODE_API_KEY" && acct.ID == "opencode" {
			found = true
			break
		}
	}
	if !found {
		t.Error("Expected OPENCODE_API_KEY to be detected")
	}
}

func TestDetectEnvKeys_SkipsEmpty(t *testing.T) {
	t.Setenv("OPENCODE_API_KEY", "")

	var result Result
	detectEnvKeys(&result)

	for _, acct := range result.Accounts {
		if acct.Provider == "opencode" {
			t.Error("Should not detect opencode when OPENCODE_API_KEY is not set")
		}
	}
}

func TestAddAccount_NoDuplicates(t *testing.T) {
	var result Result
	addAccount(&result, core.AccountConfig{ID: "test-1", Provider: "opencode"})
	addAccount(&result, core.AccountConfig{ID: "test-1", Provider: "opencode"})
	addAccount(&result, core.AccountConfig{ID: "test-2", Provider: "opencode"})

	if len(result.Accounts) != 2 {
		t.Errorf("Expected 2 accounts, got %d", len(result.Accounts))
	}
}

func TestFindBinary_UsesExtraDetectBinDirs(t *testing.T) {
	tmp := t.TempDir()
	name := "agentusage-testbin"
	path := writeFakeBinary(t, tmp, name)

	t.Setenv("PATH", "")
	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", tmp)

	got := FindBinary(name)
	if got != path {
		t.Fatalf("FindBinary() = %q, want %q", got, path)
	}
}

func TestFindBinary_SkipsNonExecutableFiles(t *testing.T) {
	tmp := t.TempDir()
	name := "agentusage-testbin-noexec"
	path := filepath.Join(tmp, name)
	if err := os.WriteFile(path, []byte("data"), 0o644); err != nil {
		t.Fatalf("write temp file: %v", err)
	}

	t.Setenv("PATH", "")
	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", tmp)

	if got := FindBinary(name); got != "" {
		t.Fatalf("FindBinary() = %q, want empty for non-executable", got)
	}
}

// setHome redirects the home directory for the test.
func setHome(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("HOME", dir)
}

// writeFakeBinary writes a fake executable that FindBinary can discover and
// returns its path.
func writeFakeBinary(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake bin %s: %v", name, err)
	}
	return p
}

// writeExe creates an executable shell script at dir/name with the given body.
func writeExe(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatalf("write executable %s: %v", name, err)
	}
	return path
}

func TestDetectGHCopilot_StandaloneBinaryDetected(t *testing.T) {
	tmp := t.TempDir()
	home := t.TempDir()

	// Create a standalone "copilot" binary (no "gh" in this dir).
	copilotBin := writeExe(t, tmp, "copilot", "exit 0")

	// Create ~/.copilot/ directory to confirm the CLI has been used.
	copilotDir := filepath.Join(home, ".copilot")
	if err := os.MkdirAll(copilotDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", copilotDir, err)
	}

	// Restrict PATH to only the temp dir. Note: FindBinary also searches
	// hardcoded system dirs (e.g. /usr/local/bin), so gh may still be
	// found on machines where it is installed. The key assertion is that the
	// standalone copilot path ends up in RuntimeHints regardless.
	t.Setenv("PATH", tmp)
	t.Setenv("HOME", home)
	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", "")

	var result Result
	detectGHCopilot(&result)

	if len(result.Tools) != 1 {
		t.Fatalf("expected 1 tool, got %d", len(result.Tools))
	}
	if result.Tools[0].Name != "GitHub Copilot CLI" {
		t.Errorf("tool name = %q, want %q", result.Tools[0].Name, "GitHub Copilot CLI")
	}

	if len(result.Accounts) != 1 {
		t.Fatalf("expected 1 account, got %d", len(result.Accounts))
	}

	acct := result.Accounts[0]
	if acct.ID != "copilot" {
		t.Errorf("account ID = %q, want %q", acct.ID, "copilot")
	}
	if acct.Provider != "copilot" {
		t.Errorf("account Provider = %q, want %q", acct.Provider, "copilot")
	}
	if acct.Auth != "cli" {
		t.Errorf("account Auth = %q, want %q", acct.Auth, "cli")
	}
	if acct.RuntimeHints == nil {
		t.Fatal("account RuntimeHints is nil")
	}
	if acct.RuntimeHints["copilot_binary"] != copilotBin {
		t.Errorf("RuntimeHints[copilot_binary] = %q, want %q", acct.RuntimeHints["copilot_binary"], copilotBin)
	}
	if acct.RuntimeHints["config_dir"] != copilotDir {
		t.Errorf("RuntimeHints[config_dir] = %q, want %q", acct.RuntimeHints["config_dir"], copilotDir)
	}
}

func TestDetectGHCopilot_StandaloneBinaryNoGH(t *testing.T) {
	// Check if gh exists in hardcoded system dirs. If it does, we cannot
	// fully isolate the "no gh" scenario without refactoring FindBinary,
	// so skip this test on machines with gh installed.
	if FindBinary("gh") != "" {
		t.Skip("gh binary found on system; cannot test no-gh fallback path")
	}

	tmp := t.TempDir()
	home := t.TempDir()

	copilotBin := writeExe(t, tmp, "copilot", "exit 0")

	copilotDir := filepath.Join(home, ".copilot")
	if err := os.MkdirAll(copilotDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", copilotDir, err)
	}

	t.Setenv("PATH", tmp)
	t.Setenv("HOME", home)
	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", "")

	var result Result
	detectGHCopilot(&result)

	if len(result.Accounts) != 1 {
		t.Fatalf("expected 1 account, got %d", len(result.Accounts))
	}

	acct := result.Accounts[0]
	// With no gh binary at all, Binary should be the standalone copilot path.
	if acct.Binary != copilotBin {
		t.Errorf("account Binary = %q, want copilot path %q (no gh available)", acct.Binary, copilotBin)
	}
}

func TestDetectGHCopilot_GHCopilotTakesPrecedence(t *testing.T) {
	tmp := t.TempDir()
	home := t.TempDir()

	// Create a fake gh binary that succeeds for "copilot --version".
	ghBin := writeExe(t, tmp, "gh", `exit 0`)

	// Also create a standalone copilot binary.
	writeExe(t, tmp, "copilot", "exit 0")

	// Create ~/.copilot/ directory.
	copilotDir := filepath.Join(home, ".copilot")
	if err := os.MkdirAll(copilotDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", copilotDir, err)
	}

	t.Setenv("PATH", tmp)
	t.Setenv("HOME", home)
	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", "")

	var result Result
	detectGHCopilot(&result)

	if len(result.Tools) != 1 {
		t.Fatalf("expected 1 tool, got %d", len(result.Tools))
	}
	// gh copilot path should be used, not standalone.
	if result.Tools[0].Name != "GitHub Copilot (gh CLI)" {
		t.Errorf("tool name = %q, want %q", result.Tools[0].Name, "GitHub Copilot (gh CLI)")
	}

	if len(result.Accounts) != 1 {
		t.Fatalf("expected 1 account, got %d", len(result.Accounts))
	}

	acct := result.Accounts[0]
	if acct.Binary != ghBin {
		t.Errorf("account Binary = %q, want gh path %q", acct.Binary, ghBin)
	}
	// gh copilot path should NOT have RuntimeHints (legacy behavior).
	if acct.RuntimeHints != nil {
		t.Errorf("account RuntimeHints should be nil for gh copilot path, got %v", acct.RuntimeHints)
	}
}

func TestDetectGHCopilot_StandaloneBinaryWithGH(t *testing.T) {
	tmp := t.TempDir()
	home := t.TempDir()

	// Create a gh binary that FAILS for "copilot --version" (extension not installed).
	ghBin := writeExe(t, tmp, "gh", `exit 1`)

	// Create a standalone copilot binary.
	copilotBin := writeExe(t, tmp, "copilot", "exit 0")

	// Create ~/.copilot/ directory.
	copilotDir := filepath.Join(home, ".copilot")
	if err := os.MkdirAll(copilotDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", copilotDir, err)
	}

	t.Setenv("PATH", tmp)
	t.Setenv("HOME", home)
	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", "")

	var result Result
	detectGHCopilot(&result)

	if len(result.Accounts) != 1 {
		t.Fatalf("expected 1 account, got %d", len(result.Accounts))
	}

	acct := result.Accounts[0]
	// gh is available but copilot extension is not, so Binary should be gh
	// (the provider uses gh api for quota calls).
	if acct.Binary != ghBin {
		t.Errorf("account Binary = %q, want gh path %q (gh available for api calls)", acct.Binary, ghBin)
	}
	if acct.RuntimeHints["copilot_binary"] != copilotBin {
		t.Errorf("RuntimeHints[copilot_binary] = %q, want %q", acct.RuntimeHints["copilot_binary"], copilotBin)
	}
}

func TestDetectGHCopilot_SkipsWithoutCopilotDir(t *testing.T) {
	tmp := t.TempDir()
	home := t.TempDir()

	// Standalone copilot binary exists, but no ~/.copilot/ directory.
	writeExe(t, tmp, "copilot", "exit 0")

	t.Setenv("PATH", tmp)
	t.Setenv("HOME", home)
	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", "")

	var result Result
	detectGHCopilot(&result)

	if len(result.Tools) != 0 {
		t.Errorf("expected 0 tools when ~/.copilot/ missing, got %d", len(result.Tools))
	}
	if len(result.Accounts) != 0 {
		t.Errorf("expected 0 accounts when ~/.copilot/ missing, got %d", len(result.Accounts))
	}
}

func TestDetectGHCopilot_SkipsWhenNoBinaries(t *testing.T) {
	tmp := t.TempDir()
	home := t.TempDir()

	// Empty PATH, no binaries at all.
	t.Setenv("PATH", tmp)
	t.Setenv("HOME", home)
	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", "")

	var result Result
	detectGHCopilot(&result)

	if len(result.Tools) != 0 {
		t.Errorf("expected 0 tools, got %d", len(result.Tools))
	}
	if len(result.Accounts) != 0 {
		t.Errorf("expected 0 accounts, got %d", len(result.Accounts))
	}
}

func TestDetectAntigravity_StaleStatusFileOnly_NotDetected(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", "")
	t.Setenv("ANTIGRAVITY_CONFIG_DIR", "")

	// Only stale status file exists
	staleStatusDir := filepath.Join(home, ".local", "state", "agentusage")
	if err := os.MkdirAll(staleStatusDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staleStatusDir, "antigravity-status.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	var result Result
	detectAntigravity(&result)

	if len(result.Accounts) != 0 {
		t.Errorf("expected 0 accounts from stale status file only, got %d", len(result.Accounts))
	}
	if len(result.Tools) != 0 {
		t.Errorf("expected 0 tools, got %d", len(result.Tools))
	}
}

func TestDetectAntigravity_ConfigDirAndMultipleBoxes_NoStatusFileHint(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", "")
	t.Setenv("ANTIGRAVITY_CONFIG_DIR", "")

	// Host config dir
	hostConfig := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(hostConfig, 0o755); err != nil {
		t.Fatal(err)
	}

	// Two container box profiles
	box1 := filepath.Join(home, ".agy-containers", "profile-alpha", ".gemini", "antigravity-cli")
	box2 := filepath.Join(home, ".agy-containers", "profile-beta", ".gemini", "antigravity-cli")
	if err := os.MkdirAll(box1, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(box2, 0o755); err != nil {
		t.Fatal(err)
	}

	var result Result
	detectAntigravity(&result)

	if len(result.Accounts) != 3 {
		t.Fatalf("expected 3 accounts (host + 2 boxes), got %d: %+v", len(result.Accounts), result.Accounts)
	}

	for _, acct := range result.Accounts {
		if hint, exists := acct.RuntimeHints["status_file"]; exists {
			t.Errorf("account %s should not emit status_file hint, got %s", acct.ID, hint)
		}
	}
}

func TestDetectCursor_StaleStatusFileOnly_NotDetected(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", "")
	t.Setenv("CURSOR_CONFIG_DIR", "")

	// Only stale status file exists
	staleStatusDir := filepath.Join(home, ".local", "state", "agentusage")
	if err := os.MkdirAll(staleStatusDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staleStatusDir, "cursor-status.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	var result Result
	detectCursor(&result)

	if len(result.Accounts) != 0 {
		t.Errorf("expected 0 accounts from stale status file only, got %d", len(result.Accounts))
	}
	if len(result.Tools) != 0 {
		t.Errorf("expected 0 tools, got %d", len(result.Tools))
	}
}

func TestDetectCursor_ConfigDirAndMultipleBoxes_NoStatusFileHint(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", "")
	t.Setenv("CURSOR_CONFIG_DIR", "")

	// Host config dir
	hostConfig := filepath.Join(home, ".cursor")
	if err := os.MkdirAll(hostConfig, 0o755); err != nil {
		t.Fatal(err)
	}

	// Container box profiles in both container directory variants
	box1 := filepath.Join(home, ".agent-containers", "devbox", ".cursor")
	box2 := filepath.Join(home, ".cursor-containers", "testbox", ".cursor")
	if err := os.MkdirAll(box1, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(box2, 0o755); err != nil {
		t.Fatal(err)
	}

	var result Result
	detectCursor(&result)

	if len(result.Accounts) != 2 {
		t.Fatalf("expected 2 box accounts, got %d: %+v", len(result.Accounts), result.Accounts)
	}

	for _, acct := range result.Accounts {
		if hint, exists := acct.RuntimeHints["status_file"]; exists {
			t.Errorf("account %s should not emit status_file hint, got %s", acct.ID, hint)
		}
	}
}

// withCleanCredentialEnv resets HOME and known env vars to safe
// defaults so credential-file probes only see what tests deliberately set up.
func withCleanCredentialEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	setHome(t, home)
	t.Setenv("PATH", "")
	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", "")
	for _, m := range envKeyMapping {
		t.Setenv(m.EnvVar, "")
	}
	return home
}

func TestProbeClaudeCodeCredentialsFile_AnnotatesExistingAccount(t *testing.T) {
	home := withCleanCredentialEnv(t)

	credPath := filepath.Join(home, ".claude", ".credentials.json")
	if err := os.MkdirAll(filepath.Dir(credPath), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	body := `{"claudeAiOauth": {"accessToken": "fake-claude-access-token", "refreshToken": "rt-fake", "expiresAt": 9999999999}}`
	if err := os.WriteFile(credPath, []byte(body), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	var result Result
	detectCredentialFiles(&result, homeDir())

	if len(result.Accounts) != 1 {
		t.Fatalf("expected 1 account, got %+v", result.Accounts)
	}
	a := result.Accounts[0]
	if a.ID != "claude-code" {
		t.Errorf("ID = %q", a.ID)
	}
	if a.Provider != "claude_code" {
		t.Errorf("Provider = %q", a.Provider)
	}
	if got := a.Hint("credential_source", ""); got == "" {
		t.Errorf("credential_source not set")
	}
}

func TestProbeGHHostsFile_AnnotatesExistingCopilot(t *testing.T) {
	home := withCleanCredentialEnv(t)
	hostsDir := filepath.Join(home, ".config", "gh")
	if err := os.MkdirAll(hostsDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	body := `github.com:
    user: test-user
    oauth_token: ghu_fake12345abcdef67890
    git_protocol: https
`
	if err := os.WriteFile(filepath.Join(hostsDir, "hosts.yml"), []byte(body), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	var result Result
	detectCredentialFiles(&result, homeDir())

	var found bool
	for _, a := range result.Accounts {
		if a.ID == "copilot" && a.Provider == "copilot" {
			found = true
			if a.Hint("credential_source", "") == "" {
				t.Errorf("credential_source not set")
			}
		}
	}
	if !found {
		t.Fatalf("expected copilot account to be created, got %+v", result.Accounts)
	}
}

func TestProbeGHHostsFile_NoOAuthTokenIsNoOp(t *testing.T) {
	home := withCleanCredentialEnv(t)
	hostsDir := filepath.Join(home, ".config", "gh")
	if err := os.MkdirAll(hostsDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	// hosts.yml without oauth_token (e.g. only user field, or alt host).
	body := `github.com:
    user: test-user
    git_protocol: https
`
	if err := os.WriteFile(filepath.Join(hostsDir, "hosts.yml"), []byte(body), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	var result Result
	detectCredentialFiles(&result, homeDir())
	if len(result.Accounts) != 0 {
		t.Errorf("expected 0 accounts when oauth_token absent, got %+v", result.Accounts)
	}
}

func TestProbeAllFiles_NoFilesPresent_NoOp(t *testing.T) {
	withCleanCredentialEnv(t)
	var result Result
	detectCredentialFiles(&result, homeDir()) // must not panic
	if len(result.Accounts) != 0 {
		t.Errorf("expected 0 accounts, got %+v", result.Accounts)
	}
}
