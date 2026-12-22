package core

import (
	"log"
	"os"
	"sync"
)

var (
	traceEnabled     bool
	traceEnabledOnce sync.Once
)

func isTraceEnabled() bool {
	traceEnabledOnce.Do(func() {
		traceEnabled = os.Getenv("AGENTUSAGE_DEBUG") != ""
	})
	return traceEnabled
}

// DebugEnabled reports whether AGENTUSAGE_DEBUG is enabled.
func DebugEnabled() bool {
	return isTraceEnabled()
}

// Tracef logs a formatted message to stderr when AGENTUSAGE_DEBUG is set.
func Tracef(format string, args ...any) {
	if DebugEnabled() {
		log.Printf("[trace] "+format, args...)
	}
}
