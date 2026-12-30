package webserve

import (
	"os"
	"path/filepath"
	"testing"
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
}

func TestBoxAdd(t *testing.T) {
	s := start(t, Options{}, nil)
	home, _ := os.UserHomeDir()

	for _, name := range []string{"", "..", "../work", "--help", "rm", "add", "login", "a;b", "a/b", "a b"} {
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
