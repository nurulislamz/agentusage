package main

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nurulislamz/agentusage/cmd"
	"github.com/nurulislamz/agentusage/internal/core"
)

func main() {
	// The tools are often installed here, and services run without it on PATH.
	home, _ := os.UserHomeDir()
	local, path := filepath.Join(home, ".local", "bin"), os.Getenv("PATH")
	if !slices.Contains(filepath.SplitList(path), local) {
		_ = os.Setenv("PATH", strings.TrimSuffix(local+":"+path, ":"))
	}
	if !core.Debug {
		log.SetOutput(io.Discard)
	}
	if cmd.NewRootCommand().Execute() != nil {
		os.Exit(1)
	}
}
