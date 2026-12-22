package cmd_test

import (
	"testing"

	"github.com/nurulislamz/agentusage/cmd"
)

func TestServeURL(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1:8080": "http://127.0.0.1:8080",
		"localhost:9090": "http://localhost:9090",
		":8080":          "http://127.0.0.1:8080",
		"0.0.0.0:8080":   "http://127.0.0.1:8080",
		"[::1]:8080":     "http://[::1]:8080",
	}
	for in, want := range cases {
		if got := cmd.ServeURL(in); got != want {
			t.Errorf("serveURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFirstNonEmpty(t *testing.T) {
	if got := cmd.FirstNonEmpty("", "  ", " keep "); got != "keep" {
		t.Errorf("got %q", got)
	}
	if got := cmd.FirstNonEmpty(); got != "" {
		t.Errorf("empty = %q", got)
	}
}

func TestNewServeCommandFlags(t *testing.T) {
	command := cmd.NewServeCommand()
	for _, name := range []string{"listen", "source", "demo", "open", "no-open", "allow-public", "base-path", "detach", "stop"} {
		if command.Flags().Lookup(name) == nil {
			t.Errorf("missing flag --%s", name)
		}
	}
}

func TestServeDetachStopMutuallyExclusive(t *testing.T) {
	command := cmd.NewServeCommand()
	command.SetArgs([]string{"--detach", "--stop"})
	if err := command.Execute(); err == nil {
		t.Fatal("expected --detach and --stop to be mutually exclusive")
	}
}
