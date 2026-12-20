package claude_code

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nurulislamz/agentusage/internal/core"
)

func TestMain(m *testing.M) {
	refreshClaudeCLIFunc = func(_ context.Context) error {
		return errors.New("cli refresh disabled in tests")
	}
	// Never read (or renew) the developer's real agentusage Claude sign-in.
	credsDir, err := os.MkdirTemp("", "claude-code-agent-oauth-")
	if err != nil {
		panic(err)
	}
	agentOAuthCredsPath = func() string { return filepath.Join(credsDir, "credentials.json") }
	code := m.Run()
	_ = os.RemoveAll(credsDir)
	os.Exit(code)
}

func testClaudeAccount(id, accountPath string) core.AccountConfig {
	acct := core.AccountConfig{ID: id}
	if accountPath != "" {
		acct.SetPath("account_config", accountPath)
	}
	return acct
}

func testClaudeAccountWithDir(id, accountPath, claudeDir string) core.AccountConfig {
	acct := testClaudeAccount(id, accountPath)
	acct.SetHint("claude_dir", claudeDir)
	return acct
}
