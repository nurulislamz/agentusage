package core

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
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

// FileExists reports whether path exists and is not a directory.
func FileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// FirstNonEmpty returns the first non-blank string from values (trimmed).
func FirstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

var pathLocks sync.Map // cleaned lock path -> *sync.Mutex

// LockFile serializes access to lockPath both within this process (mutex) and
// across processes (best-effort flock). Call the returned function to unlock.
func LockFile(lockPath string) func() {
	canonical := filepath.Clean(lockPath)
	mu, _ := pathLocks.LoadOrStore(canonical, &sync.Mutex{})
	memLock := mu.(*sync.Mutex)
	memLock.Lock()
	var f *os.File
	if opened, err := os.OpenFile(canonical, os.O_CREATE|os.O_RDWR, 0o600); err == nil {
		if syscall.Flock(int(opened.Fd()), syscall.LOCK_EX) == nil {
			f = opened
		} else {
			_ = opened.Close()
		}
	}
	return func() {
		if f != nil {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
		}
		memLock.Unlock()
	}
}

// IsTransientExecutable reports whether path looks like a `go run` or temp build.
func IsTransientExecutable(path string) bool {
	norm := func(p string) string { return strings.ToLower(filepath.Clean(p)) }
	p := norm(strings.TrimSpace(path))
	return p == "." || strings.Contains(p, "/go-build") || strings.HasPrefix(p, norm(os.TempDir()))
}

var (
	debugEnabled     bool
	debugEnabledOnce sync.Once
)

// DebugEnabled reports whether AGENTUSAGE_DEBUG is enabled.
func DebugEnabled() bool {
	debugEnabledOnce.Do(func() {
		debugEnabled = os.Getenv("AGENTUSAGE_DEBUG") != ""
	})
	return debugEnabled
}

// Tracef logs a formatted message to stderr when AGENTUSAGE_DEBUG is set.
func Tracef(format string, args ...any) {
	if DebugEnabled() {
		log.Printf("[trace] "+format, args...)
	}
}

// userLocalBinDir is $HOME/.local/bin, where `make install` and `make box`
// place agentusage and the box CLIs (agy-box, agent-box, codex-box).
func userLocalBinDir() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".local", "bin")
}

// EnsureUserLocalBinOnPATH prepends $HOME/.local/bin to PATH when it is
// missing. Systemd user units (and similar service managers) typically omit
// that directory, so box CLIs are invisible to agentusage and its children.
func EnsureUserLocalBinOnPATH() {
	if path, ok := prependUserLocalBin(os.Getenv("PATH")); ok {
		_ = os.Setenv("PATH", path)
	}
}

func prependUserLocalBin(path string) (string, bool) {
	dir := userLocalBinDir()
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
