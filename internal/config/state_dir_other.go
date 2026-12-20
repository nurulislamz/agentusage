//go:build !windows

package config

import (
	"fmt"
	"os"
	"path/filepath"
)

// platformStateDir uses the XDG state convention ~/.local/state/agentusage on Unix.
func platformStateDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("config: resolve home dir: %w", err)
	}
	return filepath.Join(home, ".local", "state", "agentusage"), nil
}
