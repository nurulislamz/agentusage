package core

import (
	"os"
	"path/filepath"
	"strings"
)

// UserLocalBinDir is $HOME/.local/bin, where `make install` and `make box`
// place agentusage and the box CLIs (agy-box, agent-box, opencode-box).
func UserLocalBinDir() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".local", "bin")
}

// EnsureUserLocalBinOnPATH prepends $HOME/.local/bin to PATH when it is
// missing. Systemd user units (and similar service managers) typically omit
// that directory, so box CLIs are invisible to agentusage and to children
// such as `agy-box … -p ping` (which then execs `agy` from PATH).
func EnsureUserLocalBinOnPATH() {
	if path, ok := prependUserLocalBin(os.Getenv("PATH")); ok {
		_ = os.Setenv("PATH", path)
	}
}

func prependUserLocalBin(path string) (string, bool) {
	dir := UserLocalBinDir()
	if dir == "" {
		return path, false
	}
	sep := string(os.PathListSeparator)
	for _, part := range strings.Split(path, sep) {
		if part == dir {
			return path, false
		}
	}
	if strings.TrimSpace(path) == "" {
		return dir, true
	}
	return dir + sep + path, true
}
