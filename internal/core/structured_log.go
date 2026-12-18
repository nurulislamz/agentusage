package core

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"strings"

	"github.com/nurulislamz/agentusage/internal/observability"
)

// StructuredLogger emits log lines in the daemon's `component=X level=Y
// event=Z key=val ...` format, so packages outside daemon (telemetry,
// detect, config, integrations) can converge on the same shape.
//
// Use NewLogger(component) per package; pass to functions that want to
// emit log lines without taking a daemon Service handle. Defaults to
// always-on; pass a Verbose() function (or the all-true ones below) to
// gate.
type StructuredLogger struct {
	component string
	verbose   func() bool
}

// NewLogger returns a logger for the given component (e.g. "telemetry",
// "detect"). All emitted lines start with `component=<component> level=...`.
func NewLogger(component string) *StructuredLogger {
	return &StructuredLogger{component: component, verbose: alwaysTrue}
}

// Infof emits an info-level line.
func (l *StructuredLogger) Infof(event, format string, args ...any) {
	l.emit("info", event, format, args...)
}

func (l *StructuredLogger) emit(level, event, format string, args ...any) {
	if l == nil || (l.verbose != nil && !l.verbose()) {
		return
	}
	prefix := "component=" + l.component + " level=" + level + " event=" + event
	var msg string
	if strings.TrimSpace(format) == "" {
		log.Print(prefix)
		msg = ""
	} else {
		msg = fmt.Sprintf(format, args...)
		log.Printf(prefix+" "+format, args...)
	}

	if observability.IsEnabled() {
		var sLevel slog.Level
		switch strings.ToLower(level) {
		case "warn", "warning":
			sLevel = slog.LevelWarn
		case "error":
			sLevel = slog.LevelError
		case "debug":
			sLevel = slog.LevelDebug
		default:
			sLevel = slog.LevelInfo
		}
		observability.EmitLog(context.Background(), sLevel, l.component, event, msg)
	}
}

func alwaysTrue() bool { return true }
