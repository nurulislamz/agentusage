// Package detect finds the AI tools and API keys already on this machine.
package detect

import (
	"bufio"
	"context"
	"encoding/json"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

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

// AutoDetect runs every detector. The first account registered under an ID
// wins, so the order is the precedence: tools, then environment variables,
// then keys found in files. The last two only note where a credential lives.
func AutoDetect() Result {
	var result Result
	home := homeDir()
	detectCursor(&result)
	detectClaudeCode(&result)
	detectCodex(&result)
	detectGHCopilot(&result)
	detectGeminiCLI(&result)
	detectAntigravity(&result)
	detectCommandCode(&result)
	detectEnvKeys(&result)
	detectShellRC(&result)
	detectOpenCodeAuth(&result)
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

// envKeyMapping lists the environment variables that hold an API key. The
// account ID equals the provider ID.
var envKeyMapping = []struct{ EnvVar, Provider string }{
	{"OPENROUTER_API_KEY", "openrouter"},
	{"DEEPSEEK_API_KEY", "deepseek"},
	{"ZEN_API_KEY", "opencode"},
	{"OPENCODE_API_KEY", "opencode"},
}

// APIKeyEnvVars lists every environment variable read as an API key.
func APIKeyEnvVars() []string {
	names := []string{"COMMAND_CODE_API_KEY"}
	for _, m := range envKeyMapping {
		names = append(names, m.EnvVar)
	}
	return names
}

func detectEnvKeys(result *Result) {
	for _, m := range envKeyMapping {
		if val := os.Getenv(m.EnvVar); val != "" {
			log.Printf("[detect] Found %s=%s", m.EnvVar, MaskKey(val))
			addAccount(result, core.AccountConfig{ID: m.Provider, Provider: m.Provider, Auth: "api_key", APIKeyEnv: m.EnvVar})
		}
	}
}

// adoptKey registers an API key found in a file.
func adoptKey(result *Result, provider, envVar, key, source string) {
	acct := core.AccountConfig{ID: provider, Provider: provider, Auth: "api_key", APIKeyEnv: envVar, Token: key}
	acct.SetHint("credential_source", source)
	if addAccount(result, acct) {
		log.Printf("[detect] %s → %s (key=%s)", source, provider, MaskKey(key))
	}
}

// detectShellRC looks for API keys exported in shell startup files, which a
// process started from a GUI launcher or a service never sourced.
func detectShellRC(result *Result) {
	home := homeDir()
	if home == "" {
		return
	}
	for _, pattern := range []string{
		".zshenv", ".zprofile", ".zshrc", ".zlogin", ".bash_profile", ".bashrc", ".profile", ".config/fish/config.fish",
		".zshrc.d/*.zsh", ".bashrc.d/*.sh", ".config/fish/conf.d/*.fish",
	} {
		paths, _ := filepath.Glob(filepath.Join(home, pattern))
		for _, path := range paths {
			f, err := os.Open(path)
			if err != nil {
				continue
			}
			scanner := bufio.NewScanner(f)
			scanner.Buffer(nil, 1<<20)
			for scanner.Scan() {
				name, value, ok := parseExportLine(scanner.Text())
				for _, m := range envKeyMapping {
					if ok && m.EnvVar == name && os.Getenv(name) == "" {
						adoptKey(result, m.Provider, name, value, "shell_rc:"+path)
					}
				}
			}
			f.Close()
		}
	}
}

// exportLineRE matches `[export ]NAME=VALUE` and fish's `set -gx NAME VALUE`.
// VALUE is a quoted or bare literal: anything a shell would have to expand or
// split doesn't match.
var exportLineRE = regexp.MustCompile(`^\s*(?:(?:export\s+)?(\w+)=|set\s+-\w*x\w*\s+(\w+)\s+)(?:'([^']+)'|"([^"$` + "`" + `]+)"|([^\s$` + "`" + `"']+?)) *;*\s*(?:\s#.*)?$`)

func parseExportLine(line string) (name, value string, ok bool) {
	m := exportLineRE.FindStringSubmatch(line)
	if m == nil {
		return "", "", false
	}
	return m[1] + m[2], m[3] + m[4] + m[5], true
}

// ApplyCredentials fills in the stored API key of every account that has none,
// and creates accounts for stored keys without one.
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
	for _, id := range slices.Sorted(maps.Keys(creds.Keys)) {
		for _, m := range envKeyMapping {
			if m.Provider == id {
				addAccount(result, core.AccountConfig{ID: id, Provider: id, Auth: "api_key", Token: creds.Keys[id]})
			}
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
// account if no detector found it (say, because the CLI isn't on PATH). The
// provider reads the secret itself at fetch time.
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

var ghTokenRE = regexp.MustCompile(`(?mi)^github\.com:.*\n(?:[ \t].*\n|\s*\n)*?[ \t]+oauth_token:[ \t]*["']?[^\s"'#]`)

// detectCredentialFiles checks the plaintext files Claude Code and gh fall
// back to when there is no system keychain.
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

	ghHosts := filepath.Join(home, ".config", "gh", "hosts.yml")
	if data, err := os.ReadFile(ghHosts); err == nil && ghTokenRE.Match(data) {
		noteCredential(result, "copilot", "copilot", "cli", "file:"+ghHosts, "")
	}
}

func runQuietly(name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).Run()
}
