//go:build windows

package config

import (
	"path/filepath"
)

// platformStateDir keeps state beside settings.json under
// %APPDATA%\agentusage\state on Windows, which has no ~/.local/state convention.
func platformStateDir() (string, error) {
	return filepath.Join(ConfigDir(), "state"), nil
}
