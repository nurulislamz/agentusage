// Package detect finds the AI tools already on this machine.
package detect

import (
	"encoding/json"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"

	"github.com/nurulislamz/agentusage/internal/core"
)

type DetectedTool struct {
	Name       string // e.g. "Cursor CLI", "Claude Code CLI"
	BinaryPath string // empty when only the config directory was found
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

// detectCredentialFiles checks Claude Code's plaintext credentials fallback.
func detectCredentialFiles(result *Result, home string) {
	claudeCreds := filepath.Join(home, ".claude", ".credentials.json")
	var creds struct {
		ClaudeAiOauth struct {
			AccessToken string `json:"accessToken"`
		} `json:"claudeAiOauth"`
	}
	readJSON(claudeCreds, &creds)
	if creds.ClaudeAiOauth.AccessToken == "" {
		return
	}
	addAccount(result, core.AccountConfig{ID: "claude-code", Provider: "claude_code", Auth: "local"})
	for i := range result.Accounts {
		if result.Accounts[i].ID == "claude-code" {
			result.Accounts[i].SetHint("credential_source", "file:"+claudeCreds)
		}
	}
}
