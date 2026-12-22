package main

import (
	"io"
	"log"
	"os"

	"github.com/nurulislamz/agentusage/cmd"
	"github.com/nurulislamz/agentusage/internal/core"
)

func main() {
	core.EnsureUserLocalBinOnPATH()

	if core.DebugEnabled() {
		log.SetOutput(os.Stderr)
	} else {
		log.SetOutput(io.Discard)
	}

	if err := cmd.NewRootCommand().Execute(); err != nil {
		os.Exit(1)
	}
}
