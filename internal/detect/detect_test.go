package detect

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nurulislamz/agentusage/internal/core"
)

func TestAutoDetect_Runs(t *testing.T) {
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

func TestAddAccount_NoDuplicates(t *testing.T) {
	var result Result
	addAccount(&result, core.AccountConfig{ID: "test-1", Provider: "codex"})
	addAccount(&result, core.AccountConfig{ID: "test-1", Provider: "codex"})
	addAccount(&result, core.AccountConfig{ID: "test-2", Provider: "codex"})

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

	if got := FindBinary(name); got != path {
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

func setHome(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("HOME", dir)
}

func writeFakeBinary(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake bin %s: %v", name, err)
	}
	return p
}

func TestDetectAntigravity_StaleStatusFileOnly_NotDetected(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", "")
	t.Setenv("ANTIGRAVITY_CONFIG_DIR", "")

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

	hostConfig := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(hostConfig, 0o755); err != nil {
		t.Fatal(err)
	}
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

	hostConfig := filepath.Join(home, ".cursor")
	if err := os.MkdirAll(hostConfig, 0o755); err != nil {
		t.Fatal(err)
	}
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

func withCleanCredentialEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	setHome(t, home)
	t.Setenv("PATH", "")
	t.Setenv("AGENTUSAGE_DETECT_BIN_DIRS", "")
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

func TestProbeAllFiles_NoFilesPresent_NoOp(t *testing.T) {
	withCleanCredentialEnv(t)
	var result Result
	detectCredentialFiles(&result, homeDir())
	if len(result.Accounts) != 0 {
		t.Errorf("expected 0 accounts, got %+v", result.Accounts)
	}
}
