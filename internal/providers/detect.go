package providers

import (
	"cmp"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

// Tool is an installed CLI.
type Tool struct{ Name, Path string }

// Accounts lists the accounts in the settings followed, with auto-detection
// on, by the others found on this machine. Settings win over detected details.
func Accounts(cfg config.Config) []core.AccountConfig {
	_, detected := Detect()
	extra := detected
	if !cfg.AutoDetect {
		extra = cfg.AutoDetectedAccounts // what was found while it was on
	}
	var out []core.AccountConfig
	has := func(list []core.AccountConfig, id string) int {
		return slices.IndexFunc(list, func(a core.AccountConfig) bool { return a.ID == id })
	}
	for _, acct := range slices.Concat(cfg.Accounts, extra) {
		if has(out, acct.ID) >= 0 {
			continue
		}
		found := core.AccountConfig{}
		if i := has(detected, acct.ID); i >= 0 {
			found = detected[i]
		}
		paths := acct.ProviderPaths
		acct.Box = found.Box
		acct.Binary = cmp.Or(acct.Binary, found.Binary)
		// Never invent the host profile for a box ID Detect missed: Fetch and
		// Re-Auth would read and rewrite the host sign-in under the box's name.
		acct.ConfigDir = cmp.Or(paths["config_dir"], found.ConfigDir)
		if acct.ConfigDir == "" && !boxAccountWithoutPaths(acct) {
			acct.ConfigDir = defaultConfigDir(acct.Provider)
		}
		acct.AuthFile = cmp.Or(paths["auth_file"], paths["oauth_token_file"])
		if acct.AuthFile == "" && acct.ConfigDir == found.ConfigDir {
			acct.AuthFile = found.AuthFile
		}
		out = append(out, acct)
	}
	return out
}

// hostAccountID is the ID Detect gives the tool's own (non-box) profile.
func hostAccountID(provider string) string {
	switch provider {
	case "cursor":
		return "cursor"
	case "codex":
		return "codex-cli"
	case "antigravity":
		return "antigravity"
	case "claude_code":
		return "claude-code"
	}
	return ""
}

// boxAccountWithoutPaths is a listed box whose folder Detect did not find.
// Auto-detected boxes are saved without ConfigDir (it is json:"-"), so after
// the folder is gone — or Detect skips it — only the ID remains.
func boxAccountWithoutPaths(acct core.AccountConfig) bool {
	if acct.Box != "" {
		return true
	}
	if acct.ID == hostAccountID(acct.Provider) {
		return false
	}
	return acct.Provider != "" && strings.HasPrefix(acct.ID, acct.Provider+"-")
}

// defaultConfigDir is where a tool keeps its settings when it isn't in a box.
func defaultConfigDir(provider string) string {
	home, _ := os.UserHomeDir()
	switch provider {
	case "cursor":
		return cmp.Or(os.Getenv("CURSOR_CONFIG_DIR"), filepath.Join(home, ".cursor"))
	case "codex":
		return cmp.Or(os.Getenv("CODEX_CONFIG_DIR"), filepath.Join(home, ".codex"))
	case "antigravity":
		return cmp.Or(os.Getenv("ANTIGRAVITY_CONFIG_DIR"), filepath.Join(home, ".gemini", "antigravity-cli"))
	}
	return ""
}

// Detect finds the supported tools on this machine and the accounts they are
// signed in to. Every box, a profile folder made by `make box`, is an account.
func Detect() (tools []Tool, accounts []core.AccountConfig) {
	home, _ := os.UserHomeDir()
	tool := func(name, command string) string {
		path := FindBinary(command)
		if path != "" {
			tools = append(tools, Tool{name, path})
		}
		return path
	}
	add := func(acct core.AccountConfig) {
		if !slices.ContainsFunc(accounts, func(a core.AccountConfig) bool { return a.ID == acct.ID }) {
			acct.Auth = "local"
			accounts = append(accounts, acct)
		}
	}
	boxes := func(folder, provider, binary string, paths func(dir string) (configDir, authFile string)) (found bool) {
		entries, _ := os.ReadDir(filepath.Join(home, folder))
		for _, entry := range entries {
			if entry.IsDir() {
				configDir, authFile := paths(filepath.Join(home, folder, entry.Name()))
				add(core.AccountConfig{ID: provider + "-" + entry.Name(), Provider: provider, Binary: binary,
					Box: entry.Name(), ConfigDir: configDir, AuthFile: authFile})
				found = true
			}
		}
		return found
	}

	bin := tool("Cursor CLI", "cursor")
	cursorPaths := func(dir string) (string, string) {
		return filepath.Join(dir, ".cursor"), filepath.Join(dir, ".config", "cursor", "auth.json")
	}
	inAgent := boxes(".agent-containers", "cursor", bin, cursorPaths)
	inCursor := boxes(".cursor-containers", "cursor", bin, cursorPaths)
	configDir := defaultConfigDir("cursor")
	if !inAgent && !inCursor && (bin != "" || dirExists(configDir)) {
		_, authFile := cursorPaths(home)
		add(core.AccountConfig{ID: "cursor", Provider: "cursor", Binary: bin, ConfigDir: configDir, AuthFile: authFile})
	}

	bin = tool("Claude Code CLI", "claude")
	authFile := filepath.Join(home, ".claude", ".credentials.json")
	if token, _, err := readClaudeCLIToken(); err != nil || token == "" {
		authFile = ""
	}
	if authFile != "" || bin != "" && core.FileExists(filepath.Join(home, ".claude.json")) {
		add(core.AccountConfig{ID: "claude-code", Provider: "claude_code", AuthFile: authFile})
	}

	bin = tool("Codex", "codex")
	codexPaths := func(dir string) (string, string) {
		if authFile := filepath.Join(dir, "auth.json"); core.FileExists(authFile) {
			return dir, authFile
		}
		return dir, ""
	}
	isCodexDir := func(dir string) bool {
		return dirExists(filepath.Join(dir, "sessions")) || core.FileExists(filepath.Join(dir, "auth.json"))
	}
	boxes(".codex-containers", "codex", bin, func(dir string) (string, string) {
		if inner := filepath.Join(dir, ".codex"); dirExists(inner) || !isCodexDir(dir) {
			dir = inner
		}
		return codexPaths(dir)
	})
	if dir := defaultConfigDir("codex"); isCodexDir(dir) {
		configDir, authFile = codexPaths(dir)
		add(core.AccountConfig{ID: "codex-cli", Provider: "codex", Binary: bin, ConfigDir: configDir, AuthFile: authFile})
	}

	bin = tool("Antigravity CLI", "agy")
	hasBoxes := boxes(".agy-containers", "antigravity", bin, func(dir string) (string, string) {
		return filepath.Join(dir, ".gemini", "antigravity-cli"), ""
	})
	configDir = defaultConfigDir("antigravity")
	if dirExists(configDir) || bin != "" && !hasBoxes {
		add(core.AccountConfig{ID: "antigravity", Provider: "antigravity", Binary: bin, ConfigDir: configDir})
	}
	return tools, accounts
}

// FindBinary searches PATH and then the usual install directories, which GUI
// launchers and services often leave off PATH. AGENTUSAGE_DETECT_BIN_DIRS
// replaces those directories, even when empty.
func FindBinary(name string) string {
	dirs, custom := os.LookupEnv("AGENTUSAGE_DETECT_BIN_DIRS")
	extra := filepath.SplitList(dirs)
	if !custom {
		home, _ := os.UserHomeDir()
		extra = []string{filepath.Join(home, ".local", "bin"), filepath.Join(home, "bin"), "/usr/local/bin", "/usr/bin", "/bin"}
	}
	for _, dir := range append([]string{""}, extra...) {
		if path, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
			return path
		}
	}
	return ""
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
