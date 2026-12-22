package detect

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nurulislamz/agentusage/internal/core"
)

func detectClaudeCode(result *Result) {
	bin := findBinary("claude")
	if bin == "" {
		return
	}

	home := homeDir()
	configDir := filepath.Join(home, ".claude")
	statsFile := filepath.Join(configDir, "stats-cache.json")
	accountFile := filepath.Join(home, ".claude.json")

	tool := DetectedTool{
		Name:       "Claude Code CLI",
		BinaryPath: bin,
		ConfigDir:  configDir,
		Type:       "cli",
	}
	result.Tools = append(result.Tools, tool)

	log.Printf("[detect] Found Claude Code CLI at %s", bin)

	hasStats := fileExists(statsFile)
	hasAccount := fileExists(accountFile)

	if hasStats || hasAccount {
		log.Printf("[detect] Claude Code data found (stats=%v, account=%v)", hasStats, hasAccount)

		acct := core.AccountConfig{
			ID:       "claude-code",
			Provider: "claude_code",
			Auth:     "local",
		}
		if hasStats {
			acct.SetPath("stats_cache", statsFile)
		}
		if hasAccount {
			acct.SetPath("account_config", accountFile)
		}
		addAccount(result, acct)
	} else {
		log.Printf("[detect] Claude Code found but no stats data at expected locations")
	}
}

// codexOpenAIAccountID is the account ID we use when adopting an OPENAI_API_KEY
// stored in ~/.codex/auth.json. It matches the canonical id used by
// detectEnvKeys so addAccount() de-dupes consistently with the env-var path.
const codexOpenAIAccountID = "openai"

func detectCodex(result *Result) {
	home := homeDir()
	bin := findBinary("codex")

	// 1. Auto-detect all active codex-box container profiles in ~/.codex-containers
	containersDir := filepath.Join(home, ".codex-containers")
	hasBoxes := false
	if dirExists(containersDir) {
		entries, err := os.ReadDir(containersDir)
		if err == nil {
			for _, entry := range entries {
				if !entry.IsDir() {
					continue
				}
				boxName := entry.Name()
				boxProfileDir := filepath.Join(containersDir, boxName)
				boxConfigDir := filepath.Join(boxProfileDir, ".codex")
				if !dirExists(boxConfigDir) {
					if dirExists(filepath.Join(boxProfileDir, "sessions")) || fileExists(filepath.Join(boxProfileDir, "auth.json")) {
						boxConfigDir = boxProfileDir
					}
				}

				boxSessionsDir := filepath.Join(boxConfigDir, "sessions")
				boxAuthFile := filepath.Join(boxConfigDir, "auth.json")
				hasBoxSessions := dirExists(boxSessionsDir)
				hasBoxAuth := fileExists(boxAuthFile)

				acct := core.AccountConfig{
					ID:           fmt.Sprintf("codex-%s", boxName),
					Provider:     "codex",
					Auth:         "local",
					Binary:       bin,
					RuntimeHints: make(map[string]string),
				}
				acct.SetHint("config_dir", boxConfigDir)
				acct.SetHint("box_name", boxName)
				if hasBoxSessions {
					acct.SetHint("sessions_dir", boxSessionsDir)
				}
				if hasBoxAuth {
					acct.SetHint("auth_file", boxAuthFile)
					email, accountID, planType, _ := extractCodexAuth(boxAuthFile)
					if email != "" {
						acct.RuntimeHints["email"] = email
					}
					if accountID != "" {
						acct.RuntimeHints["account_id"] = accountID
					}
					if planType != "" {
						acct.RuntimeHints["plan_type"] = planType
					}
				}
				addAccount(result, acct)
				hasBoxes = true
			}
		}
	}

	// 2. Default single-profile Codex config dir
	configDir := strings.TrimSpace(os.Getenv("CODEX_CONFIG_DIR"))
	if configDir == "" {
		configDir = filepath.Join(home, ".codex")
	}

	if !dirExists(configDir) && bin == "" && !hasBoxes {
		return
	}

	if bin != "" {
		tool := DetectedTool{
			Name:       "Codex",
			BinaryPath: bin,
			ConfigDir:  configDir,
			Type:       "cli",
		}
		result.Tools = append(result.Tools, tool)
		log.Printf("[detect] Found Codex CLI at %s", bin)
	}

	sessionsDir := filepath.Join(configDir, "sessions")
	authFile := filepath.Join(configDir, "auth.json")

	hasSessions := dirExists(sessionsDir)
	hasAuth := fileExists(authFile)

	if !hasSessions && !hasAuth {
		return
	}

	log.Printf("[detect] Codex CLI data found (sessions=%v, auth=%v)", hasSessions, hasAuth)

	acct := core.AccountConfig{
		ID:           "codex-cli",
		Provider:     "codex",
		Auth:         "local",
		Binary:       bin,
		RuntimeHints: make(map[string]string),
	}

	acct.SetHint("config_dir", configDir)
	acct.RuntimeHints["config_dir"] = configDir

	if hasSessions {
		acct.SetHint("sessions_dir", sessionsDir)
		acct.RuntimeHints["sessions_dir"] = sessionsDir
	}

	if hasAuth {
		acct.SetHint("auth_file", authFile)
		acct.RuntimeHints["auth_file"] = authFile
		email, accountID, planType, openaiAPIKey := extractCodexAuth(authFile)
		if email != "" {
			acct.RuntimeHints["email"] = email
			log.Printf("[detect] Codex account: %s", email)
		}
		if accountID != "" {
			acct.RuntimeHints["account_id"] = accountID
		}
		if planType != "" {
			acct.RuntimeHints["plan_type"] = planType
			log.Printf("[detect] Codex plan: %s", planType)
		}
		// When the user logged in via API key, codex stores the raw
		// OPENAI_API_KEY at the top level of auth.json (Rust struct field
		// `#[serde(rename = "OPENAI_API_KEY")] api_key`). Adopt it as a
		// standard openai account so the openai provider can use it.
		// Skip if the env var is already set — env wins over file.
		if openaiAPIKey != "" && os.Getenv("OPENAI_API_KEY") == "" {
			openai := core.AccountConfig{
				ID:       codexOpenAIAccountID,
				Provider: "openai",
				Auth:     "api_key",
				Token:    openaiAPIKey,
			}
			openai.SetHint("credential_source", "codex_auth_json")
			before := len(result.Accounts)
			addAccount(result, openai)
			if len(result.Accounts) > before {
				log.Printf("[detect] Adopted OPENAI_API_KEY from %s (key=%s)",
					authFile, maskKey(openaiAPIKey))
			}
		}
	}

	addAccount(result, acct)
}

type codexAuthFile struct {
	Tokens       codexTokens `json:"tokens"`
	AccountID    string      `json:"account_id"`
	OpenAIAPIKey string      `json:"OPENAI_API_KEY"`
}

type codexTokens struct {
	IDToken string `json:"id_token"`
}

func extractCodexAuth(authFile string) (email, accountID, planType, openaiAPIKey string) {
	data, err := os.ReadFile(authFile)
	if err != nil {
		log.Printf("[detect] Cannot read Codex auth.json: %v", err)
		return "", "", "", ""
	}

	var auth codexAuthFile
	if err := json.Unmarshal(data, &auth); err != nil {
		log.Printf("[detect] Cannot parse Codex auth.json: %v", err)
		return "", "", "", ""
	}

	accountID = auth.AccountID
	openaiAPIKey = strings.TrimSpace(auth.OpenAIAPIKey)

	if auth.Tokens.IDToken != "" {
		claims := decodeJWTPayload(auth.Tokens.IDToken)
		if claims != nil {
			if e, ok := claims["email"].(string); ok {
				email = e
			}
			if authData, ok := claims["https://api.openai.com/auth"].(map[string]interface{}); ok {
				if pt, ok := authData["chatgpt_plan_type"].(string); ok {
					planType = pt
				}
			}
		}
	}

	return email, accountID, planType, openaiAPIKey
}

func decodeJWTPayload(token string) map[string]interface{} {
	parts := strings.SplitN(token, ".", 3)
	if len(parts) < 2 {
		return nil
	}

	decoded, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil
	}

	var claims map[string]interface{}
	if err := json.Unmarshal(decoded, &claims); err != nil {
		return nil
	}
	return claims
}

func detectCommandCode(result *Result) {
	home := homeDir()
	cmdcConfigDir := ""
	if home != "" {
		cDir := filepath.Join(home, ".commandcode")
		if info, err := os.Stat(cDir); err == nil && info.IsDir() {
			cmdcConfigDir = cDir
		}
	}

	binPath := findCommandCodeBinary()
	if binPath == "" && cmdcConfigDir == "" {
		return
	}

	result.Tools = append(result.Tools, DetectedTool{
		Name:       "Command Code CLI",
		BinaryPath: binPath,
		ConfigDir:  cmdcConfigDir,
		Type:       "cli",
	})

	apiKey := findCommandCodeKey(home)

	acct := core.AccountConfig{
		ID:        "command_code",
		Provider:  "command_code",
		Auth:      "api_key",
		APIKeyEnv: "COMMAND_CODE_API_KEY",
		Token:     apiKey,
	}
	if apiKey != "" {
		acct.SetHint("credential_source", "command_code_detected")
	}
	for _, existing := range result.Accounts {
		if existing.ID == acct.ID {
			return
		}
	}
	result.Accounts = append(result.Accounts, acct)
}

func findCommandCodeBinary() string {
	for _, name := range []string{"command-code", "cmdc", "commandcode"} {
		if binPath, err := exec.LookPath(name); err == nil && binPath != "" {
			return binPath
		}
	}
	return ""
}

func findCommandCodeKey(home string) string {
	if envKey := os.Getenv("COMMAND_CODE_API_KEY"); strings.TrimSpace(envKey) != "" {
		return strings.TrimSpace(envKey)
	}
	if home == "" {
		return ""
	}
	if key := readCommandCodeAuthJSON(filepath.Join(home, ".commandcode", "auth.json")); key != "" {
		return key
	}
	return readCommandCodeSecretsEnv(filepath.Join(home, ".secrets", "commandcode.env"))
}

func readCommandCodeAuthJSON(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var payload map[string]any
	if json.Unmarshal(raw, &payload) != nil {
		return ""
	}
	if k, ok := payload["apiKey"].(string); ok && strings.TrimSpace(k) != "" {
		return strings.TrimSpace(k)
	}
	if k, ok := payload["key"].(string); ok && strings.TrimSpace(k) != "" {
		return strings.TrimSpace(k)
	}
	return ""
}

func readCommandCodeSecretsEnv(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "COMMAND_CODE_API_KEY=") {
			k := strings.TrimPrefix(line, "COMMAND_CODE_API_KEY=")
			k = strings.Trim(k, `"' `)
			if k != "" {
				return k
			}
		}
	}
	return ""
}

func detectCursor(result *Result) {
	bin := findBinary("cursor")

	home := homeDir()
	if home == "" {
		return
	}

	// 1. Auto-detect all active cursor-box container profiles in ~/.agent-containers and ~/.cursor-containers
	hasBoxes := false
	for _, containersDirName := range []string{".agent-containers", ".cursor-containers"} {
		containersDir := filepath.Join(home, containersDirName)
		if !dirExists(containersDir) {
			continue
		}
		entries, err := os.ReadDir(containersDir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			boxName := entry.Name()
			boxConfigDir := filepath.Join(containersDir, boxName, ".cursor")

			acct := core.AccountConfig{
				ID:           fmt.Sprintf("cursor-%s", boxName),
				Provider:     "cursor",
				Auth:         "local",
				Binary:       bin,
				RuntimeHints: make(map[string]string),
			}
			acct.SetHint("config_dir", boxConfigDir)
			acct.SetHint("auth_file", filepath.Join(containersDir, boxName, ".config", "cursor", "auth.json"))
			addAccount(result, acct)
			hasBoxes = true
		}
	}

	// 2. Default single-profile Cursor config dir
	configDir := strings.TrimSpace(os.Getenv("CURSOR_CONFIG_DIR"))
	if configDir == "" {
		configDir = filepath.Join(home, ".cursor")
	}

	if !dirExists(configDir) && bin == "" {
		return
	}

	if bin != "" {
		log.Printf("[detect] Found Cursor at %s", bin)
		result.Tools = append(result.Tools, DetectedTool{
			Name:       "Cursor CLI",
			BinaryPath: bin,
			ConfigDir:  configDir,
			Type:       "cli",
		})
	}

	if !hasBoxes {
		acct := core.AccountConfig{
			ID:           "cursor",
			Provider:     "cursor",
			Auth:         "local",
			Binary:       bin,
			RuntimeHints: make(map[string]string),
		}
		acct.SetHint("config_dir", configDir)
		acct.SetHint("auth_file", filepath.Join(home, ".config", "cursor", "auth.json"))
		addAccount(result, acct)
	}
}

// opencodeAuthEntry mirrors one provider's slot inside OpenCode's auth.json.
// OpenCode stores either OAuth credentials (refresh + access + expires) or a
// raw API key under the same dict key. We only care about API-key entries
// here; OAuth handling for openai/anthropic/google would require token-
// exchange against opencode.ai's auth server and is a separate piece of work.
type opencodeAuthEntry struct {
	Type string `json:"type"`
	Key  string `json:"key"`
}

// opencodeAuthMapping maps an OpenCode auth.json provider key to the matching
// agentusage provider id and the canonical account id we want the credential
// to land on. The account id is intentionally aligned with what
// detectEnvKeys produces — addAccount() de-dupes by id, so when the user
// has both an env var and an OpenCode-stored key the env-var path wins
// (it runs first in AutoDetect).
//
// Both "opencode" (the Zen catalog) and "opencode-go" (the lower-cost Go
// subscription) land on the same agentusage account id because they share the
// OPENCODE_API_KEY env var upstream and there's no operational benefit to
// representing them as two separate tiles — they hit the same Zen models
// endpoint with the same key (see github.com/anomalyco/opencode dialog-
// provider.tsx and our provider.go).
var opencodeAuthMapping = map[string]struct {
	Provider  string
	AccountID string
}{
	"moonshotai":   {"moonshot", "moonshot-ai"},
	"openrouter":   {"openrouter", "openrouter"},
	"zai":          {"zai", "zai"},
	"opencode":     {"opencode", "opencode"},
	"opencode-go":  {"opencode", "opencode"},
	"ollama-cloud": {"ollama", "ollama-cloud"},
}

// opencodeAuthPaths returns every platform-appropriate candidate path for
// OpenCode's auth.json, in priority order. Detection short-circuits on the
// first one that exists.
//
// XDG_DATA_HOME, if set, wins on every platform; opencodeAuthPlatformPaths
// supplies the per-OS rest. OpenCode resolves its data dir through the
// `xdg-basedir` JS package, which has no Windows special-case and therefore
// writes to ~/.local/share/opencode/auth.json even on Windows (see
// anomalyco/opencode#8235) — hence the XDG-style default is probed first there.
func opencodeAuthPaths() []string {
	home := homeDir()
	if home == "" {
		return nil
	}

	var paths []string
	if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
		paths = append(paths, filepath.Join(xdg, "opencode", "auth.json"))
	}
	paths = append(paths, opencodeAuthPlatformPaths(home)...)

	// Deduplicate while preserving order (XDG_DATA_HOME may resolve to the
	// same path as the default).
	seen := make(map[string]struct{}, len(paths))
	out := paths[:0]
	for _, p := range paths {
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out
}

// opencodeAuthPath returns the first existing candidate from
// opencodeAuthPaths(). Kept for backward compatibility with call sites and
// tests that wanted a single "the path" string; callers wanting fallback
// behaviour should iterate opencodeAuthPaths() directly.
func opencodeAuthPath() string {
	for _, p := range opencodeAuthPaths() {
		if fileExists(p) {
			return p
		}
	}
	// Nothing on disk — return the first candidate so callers that surface
	// "expected here" diagnostics have something to show.
	if paths := opencodeAuthPaths(); len(paths) > 0 {
		return paths[0]
	}
	return ""
}

// detectOpenCodeAuth reads OpenCode's auth.json and registers an account for
// every provider whose entry is an API key (type=="api"). OAuth entries are
// skipped: agentusage's anthropic/openai/google providers expect API keys for
// their poll-time probes; using OpenCode's chat-scoped OAuth tokens against
// /v1/usage / rate-limit endpoints would mostly 401.
func detectOpenCodeAuth(result *Result) {
	path := opencodeAuthPath()
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("[detect] OpenCode auth.json read error: %v", err)
		}
		return
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		log.Printf("[detect] OpenCode auth.json parse error: %v", err)
		return
	}

	matched := 0
	skipped := 0
	for opencodeKey, target := range opencodeAuthMapping {
		slot, ok := raw[opencodeKey]
		if !ok {
			continue
		}
		var entry opencodeAuthEntry
		if err := json.Unmarshal(slot, &entry); err != nil {
			log.Printf("[detect] OpenCode auth.json[%s] parse error: %v", opencodeKey, err)
			continue
		}
		if entry.Type != "api" {
			// OAuth or unrecognised; surface counts but don't try to use it.
			skipped++
			continue
		}
		if entry.Key == "" {
			continue
		}

		// Token is a runtime-only field (json:"-"); it lives in the account
		// in-memory and is re-populated on each AutoDetect run.
		acct := core.AccountConfig{
			ID:       target.AccountID,
			Provider: target.Provider,
			Auth:     "api_key",
			Token:    entry.Key,
		}
		acct.SetHint("credential_source", "opencode_auth_json")

		// addAccount de-dupes by ID, so if env-var detection already put
		// something on the same slot, this is a no-op — env var wins.
		before := len(result.Accounts)
		addAccount(result, acct)
		if len(result.Accounts) > before {
			matched++
			masked := maskKey(entry.Key)
			log.Printf("[detect] OpenCode auth.json: %s → %s/%s (key=%s)",
				opencodeKey, target.Provider, target.AccountID, masked)
		}
	}
	if matched > 0 || skipped > 0 {
		log.Printf("[detect] OpenCode auth.json: %d api-key accounts adopted, %d oauth/other entries skipped", matched, skipped)
	}

	// Auto-detect all active opencode-box container profiles in ~/.opencode-containers
	containersDir := filepath.Join(homeDir(), ".opencode-containers")
	detectOpenCodeBoxes(result, containersDir)
}

func detectOpenCodeBoxes(result *Result, containersDir string) {
	if !dirExists(containersDir) {
		return
	}
	entries, err := os.ReadDir(containersDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		boxName := entry.Name()
		boxAuthFile := filepath.Join(containersDir, boxName, "share", "auth.json")
		boxDBFile := filepath.Join(containersDir, boxName, "share", "opencode.db")

		acct := core.AccountConfig{
			ID:           fmt.Sprintf("opencode-%s", boxName),
			Provider:     "opencode",
			Auth:         "api_key",
			RuntimeHints: make(map[string]string),
		}
		acct.SetHint("db_path", boxDBFile)
		acct.SetHint("auth_path", boxAuthFile)
		acct.SetHint("container", boxName)

		if token := extractBoxToken(boxAuthFile); token != "" {
			acct.Token = token
			acct.SetHint("credential_source", "opencode_box_auth_json")
		}
		addAccount(result, acct)
	}
}

func extractBoxToken(boxAuthFile string) string {
	if !fileExists(boxAuthFile) {
		return ""
	}
	authData, err := os.ReadFile(boxAuthFile)
	if err != nil {
		return ""
	}
	var boxRaw map[string]json.RawMessage
	if err := json.Unmarshal(authData, &boxRaw); err != nil {
		return ""
	}
	for _, keyName := range []string{"opencode-go", "opencode"} {
		slot, ok := boxRaw[keyName]
		if !ok {
			continue
		}
		var boxEntry opencodeAuthEntry
		if err := json.Unmarshal(slot, &boxEntry); err == nil && boxEntry.Key != "" {
			return boxEntry.Key
		}
	}
	return ""
}

// opencodeAuthPlatformPaths returns the non-XDG_DATA_HOME candidates: the XDG
// default everywhere, plus Application Support on macOS (for users who pinned
// it there) and %LOCALAPPDATA% / %APPDATA% forward-compat fallbacks on Windows.
func opencodeAuthPlatformPaths(home string) []string {
	paths := []string{filepath.Join(home, ".local", "share", "opencode", "auth.json")}
	switch runtime.GOOS {
	case "darwin":
		paths = append(paths, filepath.Join(home, "Library", "Application Support", "opencode", "auth.json"))
	case "windows":
		if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
			paths = append(paths, filepath.Join(localAppData, "opencode", "auth.json"))
		}
		if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
			paths = append(paths, filepath.Join(appData, "opencode", "auth.json"))
		} else {
			paths = append(paths, filepath.Join(home, "AppData", "Roaming", "opencode", "auth.json"))
		}
	}
	return paths
}
