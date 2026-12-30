package webserve

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"syscall"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers"
	"github.com/nurulislamz/agentusage/scripts"
)

// boxProvider is a tool that can run in a box, a separate profile folder.
type boxProvider struct {
	cli string // its box launcher
	dir string // where its boxes live, under the home folder
}

var boxProviders = map[string]boxProvider{
	"cursor":      {"agent-box", ".agent-containers"},
	"codex":       {"codex-box", ".codex-containers"},
	"antigravity": {"agy-box", ".agy-containers"},
}

var boxNameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)

func validBoxName(name string) bool {
	// These names dispatch launcher subcommands before the profile is selected.
	switch name {
	case "add", "create", "new", "list", "ls", "rm", "remove", "delete", "help", "login":
		return false
	}
	return boxNameRE.MatchString(name)
}

// boxLauncher finds a box launcher, or installs scripts/box.sh as one in
// ~/.local/bin without replacing a locally managed script.
func boxLauncher(name string) (string, error) {
	if path := providers.FindBinary(name); path != "" {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	path := filepath.Join(home, ".local", "bin", name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if errors.Is(err, fs.ErrExist) {
		return path, nil
	}
	if err != nil {
		return "", err
	}
	_, err = file.Write(scripts.BoxSh)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

// canAddBox gates box creation: a public, unauthenticated dashboard must not
// launch local setup commands.
func (s *Server) canAddBox() bool {
	return !s.Demo && (s.AuthToken != "" || isLoopback(s.ListenAddr))
}

// handleBoxAdd creates a box profile on this machine. Detection is live, so
// the new account shows up by itself; the panel's Re-Auth then signs it in.
func (s *Server) handleBoxAdd(w http.ResponseWriter, r *http.Request) error {
	if !s.canAddBox() {
		return statusError{http.StatusForbidden, "Use a local or token-protected dashboard to add a box."}
	}
	provider, name := param(r, "provider"), param(r, "name")
	box, ok := boxProviders[provider]
	if !ok || !validBoxName(name) || provider == "codex" && name == "cli" {
		return badRequest("Choose a supported provider and a valid, non-reserved box name.")
	}
	cfg := s.settings()
	if !cfg.AutoDetect {
		return statusError{http.StatusConflict, "Enable account auto-detection before adding a box."}
	}
	id := provider + "-" + name
	known := func(list []core.AccountConfig) bool {
		return slices.ContainsFunc(list, func(a core.AccountConfig) bool { return a.ID == id })
	}
	if known(providers.Accounts(cfg)) {
		return statusError{http.StatusConflict, id + " already exists. Choose another name."}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return statusError{http.StatusInternalServerError, "Cannot locate the server home directory."}
	}
	if _, err := os.Lstat(filepath.Join(home, box.dir, name)); !errors.Is(err, os.ErrNotExist) {
		return statusError{http.StatusConflict, "Box path is already in use. Choose another name."}
	}
	bin, err := boxLauncher(box.cli)
	if err != nil {
		return statusError{http.StatusInternalServerError, "Could not install " + box.cli + " in ~/.local/bin."}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "add", name)
	// Its own process group, killed as a whole, as in auth.go.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	if err := cmd.Run(); err != nil {
		return statusError{http.StatusInternalServerError, "Box setup failed. Check " + box.cli + " on the server."}
	}
	if !known(providers.Accounts(s.settings())) {
		return statusError{http.StatusInternalServerError, "Could not detect the new box. Check " + box.cli + " list."}
	}
	return writeJSON(w, map[string]string{"id": id})
}
