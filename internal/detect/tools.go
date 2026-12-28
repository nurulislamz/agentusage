package detect

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/nurulislamz/agentusage/internal/core"
)

func addTool(result *Result, name, binary string) {
	log.Printf("[detect] Found %s at %q", name, binary)
	result.Tools = append(result.Tools, DetectedTool{Name: name, BinaryPath: binary})
}

// addBoxes registers an account for every container profile, which are the
// subdirectories of ~/<containers>. It reports whether there were any.
func addBoxes(result *Result, containers, provider string, box func(name, dir string) core.AccountConfig) bool {
	root := filepath.Join(homeDir(), containers)
	entries, _ := os.ReadDir(root)
	found := false
	for _, entry := range entries {
		if entry.IsDir() {
			acct := box(entry.Name(), filepath.Join(root, entry.Name()))
			acct.ID, acct.Provider = provider+"-"+entry.Name(), provider
			addAccount(result, acct)
			found = true
		}
	}
	return found
}

func detectClaudeCode(result *Result) {
	bin := FindBinary("claude")
	if bin == "" {
		return
	}
	addTool(result, "Claude Code CLI", bin)
	if path := filepath.Join(homeDir(), ".claude.json"); core.FileExists(path) {
		acct := core.AccountConfig{ID: "claude-code", Provider: "claude_code", Auth: "local"}
		acct.SetPath("account_config", path)
		addAccount(result, acct)
	}
}

func detectCodex(result *Result) {
	bin := FindBinary("codex")
	addBoxes(result, ".codex-containers", "codex", func(name, dir string) core.AccountConfig {
		configDir := filepath.Join(dir, ".codex")
		if !dirExists(configDir) && (dirExists(filepath.Join(dir, "sessions")) || core.FileExists(filepath.Join(dir, "auth.json"))) {
			configDir = dir
		}
		acct := codexAccount(bin, configDir)
		acct.SetHint("box_name", name)
		return acct
	})

	if bin != "" {
		addTool(result, "Codex", bin)
	}
	configDir := cmp.Or(strings.TrimSpace(os.Getenv("CODEX_CONFIG_DIR")), filepath.Join(homeDir(), ".codex"))
	if dirExists(filepath.Join(configDir, "sessions")) || core.FileExists(filepath.Join(configDir, "auth.json")) {
		acct := codexAccount(bin, configDir)
		acct.ID, acct.Provider = "codex-cli", "codex"
		addAccount(result, acct)
	}
}

func codexAccount(bin, configDir string) core.AccountConfig {
	acct := core.AccountConfig{Auth: "local", Binary: bin}
	acct.SetHint("config_dir", configDir)
	authFile := filepath.Join(configDir, "auth.json")
	if !core.FileExists(authFile) {
		return acct
	}
	acct.SetHint("auth_file", authFile)
	var auth struct {
		AccountID string `json:"account_id"`
		Tokens    struct {
			IDToken string `json:"id_token"`
		} `json:"tokens"`
	}
	readJSON(authFile, &auth)
	var claims struct {
		Email string `json:"email"`
		Auth  struct {
			PlanType string `json:"chatgpt_plan_type"`
		} `json:"https://api.openai.com/auth"`
	}
	if parts := strings.Split(auth.Tokens.IDToken, "."); len(parts) > 1 {
		payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
		_ = json.Unmarshal(payload, &claims)
	}
	acct.SetHint("email", claims.Email)
	acct.SetHint("plan_type", claims.Auth.PlanType)
	acct.SetHint("account_id", auth.AccountID)
	return acct
}

func detectAntigravity(result *Result) {
	bin := FindBinary("agy")
	hasBoxes := addBoxes(result, ".agy-containers", "antigravity", func(name, dir string) core.AccountConfig {
		acct := core.AccountConfig{Auth: "local", Binary: bin}
		acct.SetHint("config_dir", filepath.Join(dir, ".gemini", "antigravity-cli"))
		acct.SetHint("box_name", name)
		return acct
	})
	if bin != "" {
		addTool(result, "Antigravity CLI", bin)
	}
	configDir := cmp.Or(strings.TrimSpace(os.Getenv("ANTIGRAVITY_CONFIG_DIR")), filepath.Join(homeDir(), ".gemini", "antigravity-cli"))
	if dirExists(configDir) || bin != "" && !hasBoxes {
		acct := core.AccountConfig{ID: "antigravity", Provider: "antigravity", Auth: "local", Binary: bin}
		acct.SetHint("config_dir", configDir)
		addAccount(result, acct)
	}
}

func detectCursor(result *Result) {
	bin := FindBinary("cursor")
	account := func(home, configDir string) core.AccountConfig {
		acct := core.AccountConfig{ID: "cursor", Provider: "cursor", Auth: "local", Binary: bin}
		acct.SetHint("config_dir", configDir)
		acct.SetHint("auth_file", filepath.Join(home, ".config", "cursor", "auth.json"))
		return acct
	}
	hasBoxes := false
	for _, containers := range []string{".agent-containers", ".cursor-containers"} {
		hasBoxes = addBoxes(result, containers, "cursor", func(_, dir string) core.AccountConfig {
			return account(dir, filepath.Join(dir, ".cursor"))
		}) || hasBoxes
	}
	if bin != "" {
		addTool(result, "Cursor CLI", bin)
	}
	configDir := cmp.Or(strings.TrimSpace(os.Getenv("CURSOR_CONFIG_DIR")), filepath.Join(homeDir(), ".cursor"))
	if !hasBoxes && (bin != "" || dirExists(configDir)) {
		addAccount(result, account(homeDir(), configDir))
	}
}
