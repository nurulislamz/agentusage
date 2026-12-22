package detect

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/nurulislamz/agentusage/internal/core"
)

func addTool(result *Result, name, binary string) {
	log.Printf("[detect] Found %s at %q", name, binary)
	result.Tools = append(result.Tools, DetectedTool{Name: name, BinaryPath: binary, Type: "cli"})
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
	if path := filepath.Join(homeDir(), ".claude.json"); fileExists(path) {
		acct := core.AccountConfig{ID: "claude-code", Provider: "claude_code", Auth: "local"}
		acct.SetPath("account_config", path)
		addAccount(result, acct)
	}
}

func detectCodex(result *Result) {
	bin := FindBinary("codex")
	addBoxes(result, ".codex-containers", "codex", func(name, dir string) core.AccountConfig {
		configDir := filepath.Join(dir, ".codex")
		if !dirExists(configDir) && (dirExists(filepath.Join(dir, "sessions")) || fileExists(filepath.Join(dir, "auth.json"))) {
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
	if dirExists(filepath.Join(configDir, "sessions")) || fileExists(filepath.Join(configDir, "auth.json")) {
		acct := codexAccount(bin, configDir)
		acct.ID, acct.Provider = "codex-cli", "codex"
		addAccount(result, acct)
	}
}

func codexAccount(bin, configDir string) core.AccountConfig {
	acct := core.AccountConfig{Auth: "local", Binary: bin}
	acct.SetHint("config_dir", configDir)
	authFile := filepath.Join(configDir, "auth.json")
	if !fileExists(authFile) {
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

// detectGHCopilot prefers the gh extension over the standalone copilot CLI.
func detectGHCopilot(result *Result) {
	acct := core.AccountConfig{ID: "copilot", Provider: "copilot", Auth: "cli", Binary: FindBinary("gh")}
	if acct.Binary != "" && runQuietly(acct.Binary, "copilot", "--version") == nil {
		addTool(result, "GitHub Copilot (gh CLI)", acct.Binary)
		addAccount(result, acct)
		return
	}
	// ~/.copilot shows that the standalone CLI has been used.
	bin, dir := FindBinary("copilot"), filepath.Join(homeDir(), ".copilot")
	if bin == "" || !dirExists(dir) {
		return
	}
	addTool(result, "GitHub Copilot CLI", bin)
	acct.Binary = cmp.Or(acct.Binary, bin) // the provider queries quotas through gh
	acct.SetHint("copilot_binary", bin)
	acct.SetHint("config_dir", dir)
	addAccount(result, acct)
}

func detectGeminiCLI(result *Result) {
	bin, dir := FindBinary("gemini"), filepath.Join(homeDir(), ".gemini")
	if bin == "" || !fileExists(filepath.Join(dir, "oauth_creds.json")) &&
		!fileExists(filepath.Join(dir, "google_accounts.json")) && !fileExists(filepath.Join(dir, "settings.json")) {
		return
	}
	addTool(result, "Gemini CLI", bin)
	acct := core.AccountConfig{ID: "gemini-cli", Provider: "gemini_cli", Auth: "oauth", Binary: bin}
	acct.SetHint("config_dir", dir)
	addAccount(result, acct)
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

var commandCodeKeyRE = regexp.MustCompile(`(?m)^\s*COMMAND_CODE_API_KEY=["' ]*([^"'\s]+)`)

func detectCommandCode(result *Result) {
	home := homeDir()
	bin := cmp.Or(FindBinary("command-code"), FindBinary("cmdc"), FindBinary("commandcode"))
	if bin == "" && !dirExists(filepath.Join(home, ".commandcode")) {
		return
	}
	addTool(result, "Command Code CLI", bin)

	acct := core.AccountConfig{
		ID: "command_code", Provider: "command_code", Auth: "api_key",
		APIKeyEnv: "COMMAND_CODE_API_KEY", Token: strings.TrimSpace(os.Getenv("COMMAND_CODE_API_KEY")),
	}
	if acct.Token == "" {
		var auth struct{ APIKey, Key string }
		readJSON(filepath.Join(home, ".commandcode", "auth.json"), &auth)
		acct.Token = core.FirstNonEmpty(auth.APIKey, auth.Key)
	}
	if acct.Token == "" {
		secrets, _ := os.ReadFile(filepath.Join(home, ".secrets", "commandcode.env"))
		if m := commandCodeKeyRE.FindSubmatch(secrets); m != nil {
			acct.Token = string(m[1])
		}
	}
	if acct.Token != "" {
		acct.SetHint("credential_source", "command_code_detected")
	}
	addAccount(result, acct)
}

// opencodeAuth is OpenCode's auth.json. OAuth entries carry no key; they are
// scoped to chat and of no use against the usage endpoints.
type opencodeAuth map[string]struct {
	Key string `json:"key"`
}

// openCodeKey is the Go subscription's key or else the Zen catalog's; both
// work against the same endpoints.
func (a opencodeAuth) openCodeKey() string { return cmp.Or(a["opencode-go"].Key, a["opencode"].Key) }

func detectOpenCodeAuth(result *Result) {
	home := homeDir()
	dirs := []string{filepath.Join(home, ".local", "share")}
	if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
		dirs = append([]string{xdg}, dirs...)
	}
	if configDir, err := os.UserConfigDir(); err == nil {
		dirs = append(dirs, configDir)
	}
	for _, dir := range dirs {
		if path := filepath.Join(dir, "opencode", "auth.json"); dir != "" && fileExists(path) {
			var auth opencodeAuth
			readJSON(path, &auth)
			for provider, key := range map[string]string{"opencode": auth.openCodeKey(), "openrouter": auth["openrouter"].Key} {
				if key != "" {
					adoptKey(result, provider, "", key, "opencode_auth_json")
				}
			}
			break
		}
	}

	addBoxes(result, ".opencode-containers", "opencode", func(_, dir string) core.AccountConfig {
		var auth opencodeAuth
		readJSON(filepath.Join(dir, "share", "auth.json"), &auth)
		acct := core.AccountConfig{Auth: "api_key", Token: auth.openCodeKey()}
		if acct.Token != "" {
			acct.SetHint("credential_source", "opencode_box_auth_json")
		}
		return acct
	})
}
