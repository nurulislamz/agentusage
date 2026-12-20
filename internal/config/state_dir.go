package config

import (
	"os"
	"path/filepath"
	"strings"
)

// DefaultStateDir resolves the agentUsage state directory (snapshots, socket,
// logs). XDG_STATE_HOME wins on every platform when set; otherwise the base is
// provided by platformStateDir() in the platform-specific state_dir_*.go files.
func DefaultStateDir() (string, error) {
	if base := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); base != "" {
		return filepath.Join(base, "agentusage"), nil
	}
	return platformStateDir()
}

// DefaultSnapshotsPath returns the path to the JSON file holding the latest
// reading per account.
func DefaultSnapshotsPath() (string, error) {
	stateDir, err := DefaultStateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(stateDir, "snapshots.json"), nil
}

// DefaultSocketPath returns the path to the daemon Unix domain socket.
func DefaultSocketPath() (string, error) {
	stateDir, err := DefaultStateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(stateDir, "telemetry.sock"), nil
}
