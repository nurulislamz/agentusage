package detect

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

type DetectedTool struct {
	Name       string // e.g. "Cursor IDE", "Claude Code CLI"
	BinaryPath string // resolved path to binary, if applicable
	ConfigDir  string // path to the tool's config directory
	Type       string // "ide", "cli", "api"
}

type Result struct {
	Tools    []DetectedTool
	Accounts []core.AccountConfig

	// accountIDs is an internal index used by addAccount to avoid the
	// quadratic scan over Accounts. Always in sync with the
	// IDs in Accounts. Not exported; not part of the wire format.
	accountIDs map[string]struct{} `json:"-"`
}

func AutoDetect() Result {
	var result Result

	// Phase 1: tool-binding detectors. These may populate Token directly
	// from local stores (Cursor auth.json, Codex auth.json, Z.AI YAML)
	// and register a per-tool account ID that subsequent detectors won't
	// duplicate.
	detectCursor(&result)
	detectClaudeCode(&result)
	detectCodex(&result)
	detectGHCopilot(&result)
	detectGeminiCLI(&result)
	detectAntigravity(&result)
	detectCommandCode(&result)

	// Phase 2: process env vars. Most authoritative; runs before any
	// file-based credential adoption so a freshly-set env var always
	// overrides stale values found in dotfiles.
	detectEnvKeys(&result)

	// Phase 3: file-based credential adoption. Each detector here
	// re-checks os.Getenv per-var so it skips anything Phase 2 already
	// adopted, and addAccount is idempotent on account ID.
	detectShellRC(&result)
	detectOpenCodeAuth(&result)

	// Phase 4: credential-store probes. We only annotate accounts (or
	// create minimal placeholders) — the providers themselves still read
	// the secret value at fetch time.
	detectMacOSKeychainCredentials(&result)
	detectCredentialFiles(&result)

	return result
}

func homeDir() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return h
}

func findBinary(name string) string {
	path, err := exec.LookPath(name)
	if err != nil {
		for _, dir := range candidateBinaryDirs() {
			candidate := filepath.Join(dir, name)
			if runtime.GOOS == "windows" && filepath.Ext(candidate) == "" {
				candidate += ".exe"
			}
			if isExecutableFile(candidate) {
				return candidate
			}
		}
		return ""
	}
	return path
}

func candidateBinaryDirs() []string {
	var dirs []string

	// When AGENTUSAGE_DETECT_BIN_DIRS is explicitly set (even to empty), use
	// only its dirs + PATH and skip hardcoded system dirs. This gives tests
	// full control over binary lookup isolation.
	customVal, customSet := os.LookupEnv("AGENTUSAGE_DETECT_BIN_DIRS")
	if customSet && customVal != "" {
		parts := strings.Split(customVal, string(os.PathListSeparator))
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if part != "" {
				dirs = append(dirs, part)
			}
		}
	}

	if pathEnv := strings.TrimSpace(os.Getenv("PATH")); pathEnv != "" {
		for _, part := range strings.Split(pathEnv, string(os.PathListSeparator)) {
			part = strings.TrimSpace(part)
			if part != "" {
				dirs = append(dirs, part)
			}
		}
	}

	if !customSet {
		home := homeDir()
		if home != "" {
			dirs = append(dirs,
				filepath.Join(home, ".local", "bin"),
				filepath.Join(home, "bin"),
			)
		}

		dirs = append(dirs, "/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin")
	}
	return uniqStrings(dirs)
}

func uniqStrings(values []string) []string {
	if len(values) == 0 {
		return values
	}
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return info.Mode()&0o111 != 0
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func addAccount(result *Result, acct core.AccountConfig) {
	if result.accountIDs == nil {
		// Lazily build the index. Prevents callers that constructed a
		// Result{} literal (tests) from blowing up.
		result.accountIDs = make(map[string]struct{}, len(result.Accounts)+1)
		for _, existing := range result.Accounts {
			result.accountIDs[existing.ID] = struct{}{}
		}
	}
	if _, dup := result.accountIDs[acct.ID]; dup {
		return
	}
	result.accountIDs[acct.ID] = struct{}{}
	result.Accounts = append(result.Accounts, acct)
}

func detectGHCopilot(result *Result) {
	home := homeDir()
	if home == "" {
		return
	}

	ghBin := findBinary("gh")
	ghCopilotOK := false

	// Try gh copilot extension first (existing/deprecated path).
	// Use a 5-second timeout to prevent hanging if gh CLI is broken,
	// unauthenticated, or blocked by network/proxy issues.
	if ghBin != "" {
		log.Printf("[detect] Found gh CLI at %s", ghBin)
		ghCtx, ghCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer ghCancel()
		cmd := exec.CommandContext(ghCtx, ghBin, "copilot", "--version")
		if err := cmd.Run(); err == nil {
			ghCopilotOK = true
		} else {
			log.Printf("[detect] gh copilot extension not installed or timed out: %v", err)
		}
	}

	// If gh copilot works, register it as before.
	if ghCopilotOK {
		configDir := filepath.Join(home, ".config", "github-copilot")
		result.Tools = append(result.Tools, DetectedTool{
			Name:       "GitHub Copilot (gh CLI)",
			BinaryPath: ghBin,
			ConfigDir:  configDir,
			Type:       "cli",
		})
		addAccount(result, core.AccountConfig{
			ID:       "copilot",
			Provider: "copilot",
			Auth:     "cli",
			Binary:   ghBin,
		})
		return
	}

	// Fall back to standalone copilot binary.
	copilotBin := findBinary("copilot")
	if copilotBin == "" {
		log.Printf("[detect] No gh copilot extension or standalone copilot binary found, skipping")
		return
	}

	log.Printf("[detect] Found standalone copilot binary at %s", copilotBin)

	// Confirm the CLI has been used by checking for ~/.copilot/ directory.
	copilotDir := filepath.Join(home, ".copilot")
	if !dirExists(copilotDir) {
		log.Printf("[detect] Standalone copilot binary found but %s does not exist, skipping", copilotDir)
		return
	}

	// Determine the Binary field: prefer gh (for gh api quota calls), fall back to copilot path.
	binaryPath := copilotBin
	if ghBin != "" {
		binaryPath = ghBin
	}

	result.Tools = append(result.Tools, DetectedTool{
		Name:       "GitHub Copilot CLI",
		BinaryPath: copilotBin,
		ConfigDir:  copilotDir,
		Type:       "cli",
	})

	addAccount(result, core.AccountConfig{
		ID:       "copilot",
		Provider: "copilot",
		Auth:     "cli",
		Binary:   binaryPath,
		RuntimeHints: map[string]string{
			"copilot_binary": copilotBin,
			"config_dir":     copilotDir,
		},
	})
}

func detectGeminiCLI(result *Result) {
	bin := findBinary("gemini")
	if bin == "" {
		return
	}

	home := homeDir()
	configDir := filepath.Join(home, ".gemini")

	log.Printf("[detect] Found Gemini CLI at %s", bin)

	if !dirExists(configDir) {
		log.Printf("[detect] Gemini CLI config dir %s not found, skipping", configDir)
		return
	}

	oauthFile := filepath.Join(configDir, "oauth_creds.json")
	accountsFile := filepath.Join(configDir, "google_accounts.json")
	settingsFile := filepath.Join(configDir, "settings.json")

	hasOAuth := fileExists(oauthFile)
	hasAccounts := fileExists(accountsFile)
	hasSettings := fileExists(settingsFile)

	if !hasOAuth && !hasAccounts && !hasSettings {
		log.Printf("[detect] Gemini CLI config dir exists but no data files found, skipping")
		return
	}

	tool := DetectedTool{
		Name:       "Gemini CLI",
		BinaryPath: bin,
		ConfigDir:  configDir,
		Type:       "cli",
	}
	result.Tools = append(result.Tools, tool)

	acct := core.AccountConfig{
		ID:           "gemini-cli",
		Provider:     "gemini_cli",
		Auth:         "oauth",
		Binary:       bin,
		RuntimeHints: make(map[string]string),
	}
	acct.SetHint("config_dir", configDir)
	acct.RuntimeHints["config_dir"] = configDir

	if hasAccounts {
		if data, err := os.ReadFile(accountsFile); err == nil {
			var accounts struct {
				Active string `json:"active"`
			}
			if json.Unmarshal(data, &accounts) == nil && accounts.Active != "" {
				acct.RuntimeHints["email"] = accounts.Active
				log.Printf("[detect] Gemini CLI active account: %s", accounts.Active)
			}
		}
	}

	if v := os.Getenv("GOOGLE_CLOUD_PROJECT"); v != "" {
		acct.SetHint("project_id", v)
		acct.RuntimeHints["project_id"] = v
		log.Printf("[detect] Gemini CLI project from GOOGLE_CLOUD_PROJECT: %s", v)
	} else if v := os.Getenv("GOOGLE_CLOUD_PROJECT_ID"); v != "" {
		acct.SetHint("project_id", v)
		acct.RuntimeHints["project_id"] = v
		log.Printf("[detect] Gemini CLI project from GOOGLE_CLOUD_PROJECT_ID: %s", v)
	}

	addAccount(result, acct)
}

func detectAntigravity(result *Result) {
	bin := findBinary("agy")

	home := homeDir()
	if home == "" {
		return
	}

	// 1. Auto-detect all active agy-box container profiles in ~/.agy-containers
	containersDir := filepath.Join(home, ".agy-containers")
	hasBoxes := false
	if dirExists(containersDir) {
		entries, err := os.ReadDir(containersDir)
		if err == nil {
			for _, entry := range entries {
				if !entry.IsDir() {
					continue
				}
				boxName := entry.Name()
				boxConfigDir := filepath.Join(containersDir, boxName, ".gemini", "antigravity-cli")

				acct := core.AccountConfig{
					ID:           fmt.Sprintf("antigravity-%s", boxName),
					Provider:     "antigravity",
					Auth:         "local",
					Binary:       bin,
					RuntimeHints: make(map[string]string),
				}
				acct.SetHint("config_dir", boxConfigDir)
				acct.SetHint("box_name", boxName)
				addAccount(result, acct)
				hasBoxes = true
			}
		}
	}

	// 2. Default single-profile Antigravity CLI config dir
	configDir := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CONFIG_DIR"))
	if configDir == "" {
		configDir = filepath.Join(home, ".gemini", "antigravity-cli")
	}

	if !dirExists(configDir) && bin == "" && !hasBoxes {
		return
	}

	if bin != "" {
		log.Printf("[detect] Found Antigravity CLI at %s", bin)
		result.Tools = append(result.Tools, DetectedTool{
			Name:       "Antigravity CLI",
			BinaryPath: bin,
			ConfigDir:  configDir,
			Type:       "cli",
		})
	}

	if dirExists(configDir) || !hasBoxes {
		acct := core.AccountConfig{
			ID:           "antigravity",
			Provider:     "antigravity",
			Auth:         "local",
			Binary:       bin,
			RuntimeHints: make(map[string]string),
		}
		acct.SetHint("config_dir", configDir)
		addAccount(result, acct)
	}
}

// envKeyMappingEntry is the single source of truth for "this env var name
// belongs to this provider/account". Every file-based detector that adopts a
// raw API key — shell rc parsing, Aider .env/.aider.conf.yml, future Tier-1
// detectors — funnels through this table.
//
// AiderShortNames lists the provider tokens Aider accepts in its list-form
// `api-key:` config (e.g. `gemini=...`, `moonshotai=...`). Add new short
// names alongside the env-var entry; aider.go looks them up via
// envKeyByAiderShortName().
type envKeyMappingEntry struct {
	EnvVar    string
	Provider  string
	AccountID string
}

var envKeyMapping = []envKeyMappingEntry{
	{EnvVar: "OPENROUTER_API_KEY", Provider: "openrouter", AccountID: "openrouter"},
	{EnvVar: "DEEPSEEK_API_KEY", Provider: "deepseek", AccountID: "deepseek"},
	{EnvVar: "ZEN_API_KEY", Provider: "opencode", AccountID: "opencode"},
	{EnvVar: "OPENCODE_API_KEY", Provider: "opencode", AccountID: "opencode"},
}

// envKeyByVar indexes envKeyMapping by env-var name for O(1) lookup. Built
// once at init.
var envKeyByVar = func() map[string]envKeyMappingEntry {
	out := make(map[string]envKeyMappingEntry, len(envKeyMapping))
	for _, m := range envKeyMapping {
		out[m.EnvVar] = m
	}
	return out
}()

// adoptAPIKey is the shared "register an api_key account from a known env-var
// mapping" path. Used by every file-based detector (shell rc, Aider .env /
// YAML, future Tier-1 detectors). Honours "process env wins" by short-
// circuiting when the env var is already set, defers to addAccount's
// id-dedupe for cross-detector precedence, and emits a uniform masked log
// line on success.
func adoptAPIKey(result *Result, mapping envKeyMappingEntry, value, source string) {
	if os.Getenv(mapping.EnvVar) != "" {
		return
	}
	acct := core.AccountConfig{
		ID:        mapping.AccountID,
		Provider:  mapping.Provider,
		Auth:      "api_key",
		APIKeyEnv: mapping.EnvVar,
		Token:     value,
	}
	acct.SetHint("credential_source", source)

	before := len(result.Accounts)
	addAccount(result, acct)
	if len(result.Accounts) > before {
		log.Printf("[detect] %s → %s/%s (%s=%s)",
			source, mapping.Provider, mapping.AccountID, mapping.EnvVar, MaskKey(value))
	}
}

func detectEnvKeys(result *Result) {
	for _, mapping := range envKeyMapping {
		val := os.Getenv(mapping.EnvVar)
		if val == "" {
			continue
		}

		log.Printf("[detect] Found %s=%s", mapping.EnvVar, MaskKey(val))

		addAccount(result, core.AccountConfig{
			ID:        mapping.AccountID,
			Provider:  mapping.Provider,
			Auth:      "api_key",
			APIKeyEnv: mapping.EnvVar,
		})
	}
}

// ApplyCredentials fills in Token for accounts that have no API key from env vars,
// using stored credentials from the credentials file. It also creates new accounts
// for stored credentials that don't match any existing account.
func ApplyCredentials(result *Result) {
	creds, err := config.LoadCredentials()
	if err != nil {
		log.Printf("[detect] Failed to load credentials: %v", err)
		return
	}
	if len(creds.Keys) == 0 {
		return
	}

	// Apply to existing accounts
	applied := make(map[string]bool, len(result.Accounts))
	for i := range result.Accounts {
		acct := &result.Accounts[i]
		if acct.Token != "" || acct.ResolveAPIKey() != "" {
			applied[acct.ID] = true
			continue
		}
		if key, ok := creds.Keys[acct.ID]; ok {
			acct.Token = key
			applied[acct.ID] = true
			log.Printf("[detect] Applied stored credential for %s", acct.ID)
		}
	}

	// Create accounts for stored credentials that don't match any existing account
	for accountID, key := range creds.Keys {
		if applied[accountID] {
			continue
		}
		provider := providerForStoredCredential(accountID)
		if provider == "" {
			log.Printf("[detect] Stored credential for unknown account %s, skipping", accountID)
			continue
		}
		result.Accounts = append(result.Accounts, core.AccountConfig{
			ID:       accountID,
			Provider: provider,
			Auth:     "api_key",
			Token:    key,
		})
		log.Printf("[detect] Created account %s from stored credential", accountID)
	}
}

// providerForStoredCredential maps a stored credential's account ID to its
// provider. Linear scan over envKeyMapping; the table is small and this runs
// at most once per stored credential.
func providerForStoredCredential(accountID string) string {
	for _, mapping := range envKeyMapping {
		if mapping.AccountID == accountID {
			return mapping.Provider
		}
	}
	return ""
}

func (r Result) Summary() string {
	var sb strings.Builder
	if len(r.Tools) > 0 {
		sb.WriteString(fmt.Sprintf("Detected %d tool(s):\n", len(r.Tools)))
		for _, t := range r.Tools {
			sb.WriteString(fmt.Sprintf("  • %s (%s)", t.Name, t.Type))
			if t.BinaryPath != "" {
				sb.WriteString(fmt.Sprintf(" at %s", t.BinaryPath))
			}
			sb.WriteString("\n")
		}
	}
	if len(r.Accounts) > 0 {
		sb.WriteString(fmt.Sprintf("Auto-configured %d account(s):\n", len(r.Accounts)))
		for _, a := range r.Accounts {
			sb.WriteString(fmt.Sprintf("  • %s (provider: %s)\n", a.ID, a.Provider))
		}
	}
	if len(r.Tools) == 0 && len(r.Accounts) == 0 {
		sb.WriteString("No AI tools or API keys detected on this workstation.\n")
	}
	return sb.String()
}

// MaskKey returns a redacted form of a secret suitable for logging:
// "first4...last4" for keys longer than 12 characters, "****" otherwise.
// Whitespace around the input is trimmed before measuring length so that
// values pulled from rc files (which may have trailing newlines) mask the
// same way as values pulled from env vars.
//
// This is the single source of truth for credential redaction across both
// the internal/detect package and the cmd doctor --detect report.
func MaskKey(key string) string {
	key = strings.TrimSpace(key)
	if len(key) <= 12 {
		return "****"
	}
	return key[:4] + "..." + key[len(key)-4:]
}

// maskKey is a package-private alias kept for terse use inside the detect
// package's own logging. New code may use either.
func maskKey(key string) string { return MaskKey(key) }

// detectCredentialFiles probes a small set of well-known credential files
// that AI CLIs and adjacent tools write outside our existing tool detectors:
//
//   - Claude Code CLI on Linux/Windows: ~/.claude/.credentials.json (JSON
//     with accessToken/refreshToken) — the file equivalent of the macOS
//     "Claude Code-credentials" keychain entry, used on platforms without a
//     local keychain daemon. Confirmed via Anthropic's authentication docs.
//   - GitHub CLI: ~/.config/gh/hosts.yml (Linux/macOS) or
//     %APPDATA%/GitHub CLI/hosts.yml (Windows). Plaintext fallback when the
//     system keychain is unavailable; contains a usable OAuth token.
//   - Google Cloud ADC: ~/.config/gcloud/application_default_credentials.json
//     (or %APPDATA%/gcloud/...) — refresh token usable for Gemini / Vertex.
//
// We never extract OAuth refresh values into Token here — those need a
// provider-specific refresh exchange before they're usable. We surface
// presence with a credential_source hint so the user can see "yes, agentUsage
// found your credential" via `agentusage detect`.
func detectCredentialFiles(result *Result) {
	probeClaudeCodeCredentialsFile(result)
	probeGHHostsFile(result)
	probeGcloudADCFile(result)
}

// probeClaudeCodeCredentialsFile annotates / creates a claude-code account
// when the OAuth credentials file is present. Skipped on macOS — the
// keychain probe in detectMacOSKeychainCredentials covers that platform.
func probeClaudeCodeCredentialsFile(result *Result) {
	if runtime.GOOS == "darwin" {
		return
	}
	home := homeDir()
	if home == "" {
		return
	}
	path := filepath.Join(home, ".claude", ".credentials.json")
	if !fileExists(path) {
		return
	}

	// Quick parse to confirm it has an accessToken — avoids annotating on a
	// truncated / aborted-login file. We don't expose the value.
	data, err := os.ReadFile(path)
	if err != nil {
		log.Printf("[detect] claude code credentials read error: %v", err)
		return
	}
	var creds struct {
		AccessToken string `json:"accessToken"`
	}
	if err := json.Unmarshal(data, &creds); err != nil || creds.AccessToken == "" {
		return
	}

	source := "file:" + path
	annotateOrCreateAccount(result, "claude-code", "claude_code", "local", source,
		filepath.Join(home, ".claude"))
	log.Printf("[detect] claude code credentials present at %s", path)
}

// probeGHHostsFile annotates / creates a copilot account when the gh CLI
// stored an OAuth token in plaintext (no system keychain available, e.g.
// CI / SSH boxes).
func probeGHHostsFile(result *Result) {
	home := homeDir()
	if home == "" {
		return
	}
	path := ghHostsPath(home)
	if path == "" || !fileExists(path) {
		return
	}

	data, err := os.ReadFile(path)
	if err != nil {
		log.Printf("[detect] gh hosts.yml read error: %v", err)
		return
	}
	// hosts.yml is keyed by hostname; we only care about github.com having
	// an oauth_token. Top-level structure is `<host>: { oauth_token: ..., user: ... }`.
	token := githubOAuthTokenFromHostsYML(data)
	if token == "" {
		return
	}

	source := "file:" + path
	annotateOrCreateAccount(result, "copilot", "copilot", "cli", source, "")
	log.Printf("[detect] gh hosts.yml github.com oauth_token present (%s)", MaskKey(token))
}

func githubOAuthTokenFromHostsYML(data []byte) string {
	inGitHub := false
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimRight(raw, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indented := line[0] == ' ' || line[0] == '\t'
		if !indented {
			host, _, ok := strings.Cut(trimmed, ":")
			inGitHub = ok && strings.EqualFold(strings.TrimSpace(host), "github.com")
			continue
		}
		if !inGitHub {
			continue
		}
		key, value, ok := strings.Cut(trimmed, ":")
		if !ok || !strings.EqualFold(strings.TrimSpace(key), "oauth_token") {
			continue
		}
		return unquoteYAMLScalar(strings.TrimSpace(value))
	}
	return ""
}

func unquoteYAMLScalar(value string) string {
	if len(value) >= 2 {
		if (value[0] == '"' && value[len(value)-1] == '"') || (value[0] == '\'' && value[len(value)-1] == '\'') {
			return value[1 : len(value)-1]
		}
	}
	if i := strings.Index(value, " #"); i >= 0 {
		return strings.TrimSpace(value[:i])
	}
	return value
}

// probeGcloudADCFile surfaces presence of Application Default Credentials
// (refresh token usable for Gemini / Vertex). We don't currently auto-create
// a Vertex provider account — the file's mere presence is informational.
// When the gemini_api or gemini_cli account is already registered we
// annotate it with "you also have ADC" so users can see the relationship in
// `agentusage detect`.
func probeGcloudADCFile(result *Result) {
	home := homeDir()
	if home == "" {
		return
	}
	path := gcloudADCPath(home)
	if path == "" || !fileExists(path) {
		return
	}

	data, err := os.ReadFile(path)
	if err != nil {
		log.Printf("[detect] gcloud ADC read error: %v", err)
		return
	}
	var creds struct {
		Type         string `json:"type"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(data, &creds); err != nil {
		log.Printf("[detect] gcloud ADC parse error: %v", err)
		return
	}
	if creds.Type != "authorized_user" || creds.RefreshToken == "" {
		// Service-account JSON or partial file; skip.
		return
	}

	hint := "file:" + path
	annotated := false
	for i := range result.Accounts {
		if result.Accounts[i].Provider == "gemini_api" || result.Accounts[i].Provider == "gemini_cli" {
			result.Accounts[i].SetHint("gcloud_adc", hint)
			annotated = true
		}
	}
	if annotated {
		log.Printf("[detect] gcloud ADC present at %s (annotated existing gemini account)", path)
	} else {
		log.Printf("[detect] gcloud ADC present at %s (no gemini account to annotate)", path)
	}
}

// ghHostsPath returns the platform-specific path to gh CLI's hosts.yml.
func ghHostsPath(home string) string {
	switch runtime.GOOS {
	case "windows":
		if v := os.Getenv("APPDATA"); v != "" {
			return filepath.Join(v, "GitHub CLI", "hosts.yml")
		}
		return filepath.Join(home, "AppData", "Roaming", "GitHub CLI", "hosts.yml")
	default:
		return filepath.Join(home, ".config", "gh", "hosts.yml")
	}
}

// gcloudADCPath returns the platform-specific path to the gcloud ADC file.
func gcloudADCPath(home string) string {
	switch runtime.GOOS {
	case "windows":
		if v := os.Getenv("APPDATA"); v != "" {
			return filepath.Join(v, "gcloud", "application_default_credentials.json")
		}
		return filepath.Join(home, "AppData", "Roaming", "gcloud", "application_default_credentials.json")
	default:
		return filepath.Join(home, ".config", "gcloud", "application_default_credentials.json")
	}
}

// annotateOrCreateAccount sets credential_source on an existing account with
// the given ID, or registers a minimal new account if none exists. Used by
// file-based and keychain-style detectors that surface presence without a
// directly-usable Token.
func annotateOrCreateAccount(result *Result, accountID, provider, auth, source, defaultConfigDir string) {
	for i := range result.Accounts {
		if result.Accounts[i].ID == accountID {
			result.Accounts[i].SetHint("credential_source", source)
			return
		}
	}
	acct := core.AccountConfig{
		ID:       accountID,
		Provider: provider,
		Auth:     auth,
	}
	acct.SetHint("credential_source", source)
	if defaultConfigDir != "" {
		acct.SetPath("config_dir", defaultConfigDir)
	}
	addAccount(result, acct)
}

// detectMacOSKeychainCredentials probes well-known macOS keychain entries
// produced by AI CLIs and ensures we surface any account they imply.
//
// We do NOT extract the secret value here. Each consuming provider already
// knows how to read its own keychain entry at fetch time (claude_code does
// this in usage_api.go). This detector exists so:
//
//  1. Auto-detect picks up the account even if file-based detection missed
//     it — for example when the CLI's binary isn't on $PATH but its
//     keychain entry is present (SSH/devcontainer scenarios).
//  2. The `agentusage detect` debug command can show the user which keychain
//     entries are populated and where each credential comes from.
//
// The probe uses /usr/bin/security with a short timeout. The user gets a
// keychain unlock prompt the first time; subsequent calls within the same
// session are silent.
// keychainProbe describes one well-known credential entry in the macOS
// keychain. Adding a new AI CLI's keychain integration is a one-liner here.
type keychainProbe struct {
	Service          string // keychain item service name
	AccountID        string // account ID we annotate or create
	Provider         string // provider ID for new-account path
	Auth             string // auth mode for new-account path
	ProvenanceSource string // value written to the credential_source hint
	DefaultConfigDir string // optional: relative-to-home dir set on new accounts
}

var keychainProbes = []keychainProbe{
	// Anthropic Claude Code CLI on macOS. Service name confirmed via
	// anthropics/claude-code issues #9403, #37512, #44089.
	{
		Service:          "Claude Code-credentials",
		AccountID:        "claude-code",
		Provider:         "claude_code",
		Auth:             "local",
		ProvenanceSource: "keychain:Claude Code-credentials",
		DefaultConfigDir: ".claude",
	},
	// Codex CLI when cli_auth_credentials_store=keyring (the default
	// on macOS when keychain is reachable). The stored value is an OpenAI
	// OAuth access token; the codex provider reads its own auth.json and
	// can refresh as needed. We annotate so users can see where the secret
	// is held. Service confirmed via openai/codex issue #16728.
	{
		Service:          "Codex Auth",
		AccountID:        "codex-cli",
		Provider:         "codex",
		Auth:             "local",
		ProvenanceSource: "keychain:Codex Auth",
		DefaultConfigDir: ".codex",
	},
}

func detectMacOSKeychainCredentials(result *Result) {
	// macOS only: the supported CLIs keep nothing in Linux's Secret Service
	// or Windows' Credential Manager.
	if runtime.GOOS != "darwin" {
		return
	}
	for _, p := range keychainProbes {
		if !keychainGenericPasswordExists(p.Service) {
			continue
		}
		log.Printf("[detect] macOS keychain entry present: %s", p.Service)

		// Annotate the existing account if file-based detection already
		// registered it.
		annotated := false
		for i := range result.Accounts {
			if result.Accounts[i].ID == p.AccountID {
				result.Accounts[i].SetHint("credential_source", p.ProvenanceSource)
				annotated = true
				break
			}
		}
		if annotated {
			continue
		}

		// File-based detection didn't fire (binary off PATH, config dir
		// missing, etc). Register a minimal account so the provider has
		// something to bind to.
		acct := core.AccountConfig{
			ID:       p.AccountID,
			Provider: p.Provider,
			Auth:     p.Auth,
		}
		acct.SetHint("credential_source", p.ProvenanceSource)
		if home := homeDir(); home != "" && p.DefaultConfigDir != "" {
			acct.SetPath("config_dir", filepath.Join(home, p.DefaultConfigDir))
		}
		addAccount(result, acct)
	}
}

// keychainGenericPasswordExists returns true if `security find-generic-password
// -s <service>` succeeds (i.e. an item with that service name exists). We
// don't request -g (the password) so this probe doesn't show the secret in
// stdout, doesn't decrypt anything, and triggers a quieter UX.
func keychainGenericPasswordExists(service string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "/usr/bin/security", "find-generic-password", "-s", service)
	if err := cmd.Run(); err != nil {
		return false
	}
	return true
}
