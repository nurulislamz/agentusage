package webserve

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

func TestBoxAddRefused(t *testing.T) {
	// Demo mode and a public dashboard without a token must not create boxes.
	for _, opts := range []Options{
		{Demo: true},
		{ListenAddr: "0.0.0.0:8080", AllowPublic: true},
	} {
		s := start(t, opts, nil)
		want(t, s, "POST", "/actions/boxes/add", "provider=codex&name=work", 403)
	}

	demo := start(t, Options{Demo: true, AuthToken: "s3cret"}, nil)
	if w := ask(demo, "POST", "/actions/boxes/add", "provider=codex&name=work", "Authorization", "Bearer s3cret"); w.Code != 403 {
		t.Fatalf("demo with token: %d, want 403: %s", w.Code, w.Body)
	}

	off := start(t, Options{}, func(cfg *config.Config) { cfg.AutoDetect = false })
	home, _ := os.UserHomeDir()
	want(t, off, "POST", "/actions/boxes/add", "provider=codex&name=work", 409, "auto-detection")
	if _, err := os.Stat(filepath.Join(home, ".local", "bin", "codex-box")); err == nil {
		t.Fatal("disabled auto-detect installed a launcher")
	}

	// A public dashboard with a token may add boxes; the request still needs the token.
	pub := start(t, Options{ListenAddr: "0.0.0.0:8080", AllowPublic: true, AuthToken: "s3cret"}, func(cfg *config.Config) {
		cfg.AutoDetect = false
	})
	if w := ask(pub, "POST", "/actions/boxes/add", "provider=codex&name=work"); w.Code != 401 {
		t.Fatalf("public without bearer: %d, want 401: %s", w.Code, w.Body)
	}
	if w := ask(pub, "POST", "/actions/boxes/add", "provider=codex&name=work", "Authorization", "Bearer s3cret"); w.Code != 409 {
		t.Fatalf("public with token: %d, want 409: %s", w.Code, w.Body)
	}
}

func TestBoxAdd(t *testing.T) {
	s := start(t, Options{}, nil)
	home, _ := os.UserHomeDir()

	for _, name := range []string{"", "..", "../work", "--help", "rm", "add", "login", "create", "new", "list", "ls", "remove", "delete", "help", "a;b", "a/b", "a b", "-work", ".hidden", strings.Repeat("n", 65)} {
		want(t, s, "POST", "/actions/boxes/add", "provider=codex&name="+name, 400)
	}
	want(t, s, "POST", "/actions/boxes/add", "provider=opencode&name=work", 400)
	want(t, s, "POST", "/actions/boxes/add", "provider=codex&name=cli", 400)

	for provider, box := range boxProviders {
		body := "provider=" + provider + "&name=work"
		want(t, s, "POST", "/actions/boxes/add", body, 200, `"id":"`+provider+`-work"`)
		want(t, s, "POST", "/actions/boxes/add", body, 409) // already exists
		if _, err := os.Stat(filepath.Join(home, box.dir, "work")); err != nil {
			t.Fatal(err)
		}
	}
	// The launcher was installed from the embedded box.sh.
	if _, err := os.Stat(filepath.Join(home, ".local", "bin", "agent-box")); err != nil {
		t.Fatal(err)
	}
	// The new accounts are detected, so the panel offers them Re-Auth.
	want(t, s, "GET", "/partial/providers", "", 200, "codex-work", "data-reauth")
}

func TestBoxAddConflicts(t *testing.T) {
	s := start(t, Options{}, nil)
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".codex-containers")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "taken"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	want(t, s, "POST", "/actions/boxes/add", "provider=codex&name=taken", 409, "already in use")
	if _, err := os.Stat(filepath.Join(home, ".local", "bin", "codex-box")); err == nil {
		t.Fatal("existing path installed a launcher")
	}

	known := start(t, Options{}, func(cfg *config.Config) {
		cfg.Accounts = []core.AccountConfig{{ID: "codex-work", Provider: "codex"}}
	})
	want(t, known, "POST", "/actions/boxes/add", "provider=codex&name=work", 409, "already exists")
}
