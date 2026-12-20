package claude_code

import (
	"os"
	"path/filepath"
)

// LocalSourcePaths returns the minimal local files the provider monitors for
// account and credential updates.
func (p *Provider) LocalSourcePaths() []string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	return []string{
		filepath.Join(home, ".claude.json"),
		filepath.Join(home, ".claude", ".credentials.json"),
	}
}
