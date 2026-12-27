// Package detect finds the AI tools already on this machine.
package detect

import (
	"encoding/json"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

type DetectedTool struct {
	Name       string // e.g. "Cursor CLI", "Claude Code CLI"
	BinaryPath string // empty when only the config directory was found
	Type       string // always "cli" so far
}

type Result struct {
	Tools    []DetectedTool
	Accounts []core.AccountConfig
}

// AutoDetect runs every detector. The first account registered under an ID wins.
func AutoDetect() Result {
	var result Result
	home := homeDir()
	detectCursor(&result)
	detectClaudeCode(&result)
	detectCodex(&result)
	detectAntigravity(&result)
	detectCredentialFiles(&result, home)
	return result
}

func homeDir() string {
	home, _ := os.UserHomeDir()
	return home
}

// FindBinary searches PATH and then the usual install directories, which GUI
// launchers and services often leave off PATH. AGENTUSAGE_DETECT_BIN_DIRS
// replaces those directories, even when empty.
func FindBinary(name string) string {
	dirs, custom := os.LookupEnv("AGENTUSAGE_DETECT_BIN_DIRS")
	extra := filepath.SplitList(dirs)
	if !custom {
		home := homeDir()
		extra = []string{filepath.Join(home, ".local", "bin"), filepath.Join(home, "bin"), "/usr/local/bin", "/usr/bin", "/bin"}
	}
	path, err := exec.LookPath(name)
	for _, dir := range extra {
		if err == nil {
			break
		}
		path, err = exec.LookPath(filepath.Join(dir, name))
	}
	if err != nil {
		return ""
	}
	return path
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func readJSON(path string, out any) {
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, out)
	}
	if err != nil && !os.IsNotExist(err) {
		log.Printf("[detect] %s: %v", path, err)
	}
}

// addAccount registers acct unless its ID is taken, and reports whether it did.
func addAccount(result *Result, acct core.AccountConfig) bool {
	if slices.ContainsFunc(result.Accounts, func(a core.AccountConfig) bool { return a.ID == acct.ID }) {
		return false
	}
	result.Accounts = append(result.Accounts, acct)
	return true
}

// ApplyCredentials fills in the stored API key of every account that has none.
func ApplyCredentials(result *Result) {
	creds, err := config.LoadCredentials()
	if err != nil {
		log.Printf("[detect] Failed to load credentials: %v", err)
		return
	}
	for i := range result.Accounts {
		if acct := &result.Accounts[i]; acct.ResolveAPIKey() == "" {
			acct.Token = creds.Keys[acct.ID]
		}
	}
}

// MaskKey returns a redacted form of a secret suitable for logging:
// "first4...last4" for keys longer than 12 characters, "****" otherwise.
func MaskKey(key string) string {
	key = strings.TrimSpace(key)
	if len(key) <= 12 {
		return "****"
	}
	return key[:4] + "..." + key[len(key)-4:]
}

// noteCredential records where an account's credential lives, creating the
// account if no detector found it. The provider reads the secret at fetch time.
func noteCredential(result *Result, id, provider, auth, source, configDir string) {
	acct := core.AccountConfig{ID: id, Provider: provider, Auth: auth}
	acct.SetPath("config_dir", configDir)
	addAccount(result, acct)
	for i := range result.Accounts {
		if result.Accounts[i].ID == id {
			result.Accounts[i].SetHint("credential_source", source)
		}
	}
}

// detectCredentialFiles checks Claude Code's plaintext credentials fallback.
func detectCredentialFiles(result *Result, home string) {
	claudeDir := filepath.Join(home, ".claude")
	claudeCreds := filepath.Join(claudeDir, ".credentials.json")
	var creds struct {
		ClaudeAiOauth struct {
			AccessToken string `json:"accessToken"`
		} `json:"claudeAiOauth"`
	}
	readJSON(claudeCreds, &creds)
	if creds.ClaudeAiOauth.AccessToken != "" {
		noteCredential(result, "claude-code", "claude_code", "local", "file:"+claudeCreds, claudeDir)
	}
}
