package cursor

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nurulislamz/agentusage/internal/core"
)

func TestMain(m *testing.M) {
	// Do not read the developer's real Cursor auth.json during tests.
	home, err := os.MkdirTemp("", "agentusage-cursor-tests-home-")
	if err != nil {
		panic(err)
	}
	_ = os.Setenv("HOME", home)
	code := m.Run()
	_ = os.RemoveAll(home)
	os.Exit(code)
}

func TestResolveCursorAccessToken_ReadsAuthJSON(t *testing.T) {
	dir := t.TempDir()
	authFile := filepath.Join(dir, "auth.json")
	if err := os.WriteFile(authFile, []byte(`{"accessToken":"from-auth-json"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	token, _ := resolveCursorAccessToken(core.AccountConfig{
		ID:       "cursor",
		Provider: "cursor",
		ProviderPaths: map[string]string{
			"auth_file": authFile,
		},
	})
	if token != "from-auth-json" {
		t.Fatalf("token = %q, want from-auth-json", token)
	}
}
