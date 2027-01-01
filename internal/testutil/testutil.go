// Package testutil holds what the tests of several packages need.
package testutil

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Home gives the test an empty home folder, away from the real sign-ins. Only
// the tools in its bin folder are found.
func Home(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	for name, value := range map[string]string{
		"HOME": home, "XDG_STATE_HOME": filepath.Join(home, "state"), "PATH": bin, "AGENTUSAGE_DETECT_BIN_DIRS": bin,
		"CODEX_CONFIG_DIR": "", "CURSOR_CONFIG_DIR": "", "ANTIGRAVITY_CONFIG_DIR": "",
		"AGENTUSAGE_THEME_DIR": "", "AGENTUSAGE_SERVE_TOKEN": "", "AGENTUSAGE_SERVE_BASE_PATH": "",
	} {
		t.Setenv(name, value)
	}
	return home
}

// Write makes a file that can be run, and its folders.
func Write(t *testing.T, content string, path ...string) string {
	t.Helper()
	file := filepath.Join(path...)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	return file
}

// Set changes a variable until the test ends.
func Set[T any](t *testing.T, variable *T, value T) {
	old := *variable
	*variable = value
	t.Cleanup(func() { *variable = old })
}

// Contains checks that text has each of the parts, or doesn't after "!".
func Contains(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if part, not := strings.CutPrefix(part, "!"); strings.Contains(text, part) == not {
			t.Errorf("contains %q = %v, in:\n%s", part, not, text)
		}
	}
}
