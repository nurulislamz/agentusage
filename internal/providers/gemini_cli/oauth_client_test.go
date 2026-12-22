package gemini_cli

import (
	"os"
	"path/filepath"
	"testing"
)

// stubOAuthClient makes token refreshes use a fake client for the test.
func stubOAuthClient(t *testing.T) {
	t.Helper()
	orig := loadOAuthClient
	loadOAuthClient = func() (oauthClient, error) {
		return oauthClient{id: "123-test.apps.googleusercontent.com", secret: "GOCSPX-test"}, nil
	}
	t.Cleanup(func() { loadOAuthClient = orig })
}

func TestFindOAuthClientIn(t *testing.T) {
	const (
		id     = "123456789-abcdef.apps.googleusercontent.com"
		secret = "GOCSPX-fake_Secret-value"
	)
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("bundle", func(t *testing.T) {
		pkg := t.TempDir()
		write(filepath.Join(pkg, "bundle", "chunk-A.js"), `var OTHER_SECRET = "GOCSPX-unrelated";`)
		write(filepath.Join(pkg, "bundle", "chunk-B.js"),
			`var OAUTH_CLIENT_ID = "`+id+`";`+"\n"+`var OAUTH_CLIENT_SECRET = "`+secret+`";`)
		got, ok := findOAuthClientIn(pkg)
		if !ok || got.id != id || got.secret != secret {
			t.Fatalf("got %+v ok=%v", got, ok)
		}
	})

	t.Run("legacy core package", func(t *testing.T) {
		pkg := t.TempDir()
		write(filepath.Join(pkg, "node_modules", "@google", "gemini-cli-core", "dist", "src", "code_assist", "oauth2.js"),
			`const OAUTH_CLIENT_ID = '`+id+`';`+"\n"+`const OAUTH_CLIENT_SECRET = '`+secret+`';`)
		got, ok := findOAuthClientIn(pkg)
		if !ok || got.id != id || got.secret != secret {
			t.Fatalf("got %+v ok=%v", got, ok)
		}
	})

	t.Run("missing", func(t *testing.T) {
		if _, ok := findOAuthClientIn(t.TempDir()); ok {
			t.Fatal("expected not found")
		}
	})
}
