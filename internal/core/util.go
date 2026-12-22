package core

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// WriteFileAtomic replaces path with data through a temp file in the same
// directory (created 0600) that is synced, then renamed into place, so
// readers never see a partial file. The directory must already exist.
func WriteFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op once renamed
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// FirstNonEmpty returns the first non-blank string from values (trimmed).
func FirstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

var (
	traceEnabled     bool
	traceEnabledOnce sync.Once
)

func isTraceEnabled() bool {
	traceEnabledOnce.Do(func() {
		traceEnabled = os.Getenv("AGENTUSAGE_DEBUG") != ""
	})
	return traceEnabled
}

// DebugEnabled reports whether AGENTUSAGE_DEBUG is enabled.
func DebugEnabled() bool {
	return isTraceEnabled()
}

// Tracef logs a formatted message to stderr when AGENTUSAGE_DEBUG is set.
func Tracef(format string, args ...any) {
	if DebugEnabled() {
		log.Printf("[trace] "+format, args...)
	}
}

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
