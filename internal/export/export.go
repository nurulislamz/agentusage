package export

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/daemon"
)

// runner bundles the orchestration dependencies so tests can swap them out.
type runner struct {
	direct     *directCollector
	dmn        *daemonCollector
	stderr     io.Writer
	now        func() time.Time
	openOutput func(path string) (io.WriteCloser, error)
}

// Collect resolves the requested source and returns the current usage
// snapshots without encoding them. It is the reusable headless data path
// behind both `agentusage export` and the report subcommands. The returned
// Source reflects what was actually used (SourceAuto may resolve to either
// daemon or direct).
func Collect(ctx context.Context, src Source) ([]core.UsageSnapshot, Source, error) {
	if src == "" {
		src = SourceAuto
	}
	switch src {
	case SourceAuto, SourceDirect, SourceDaemon:
	default:
		return nil, src, fmt.Errorf("export: unsupported source %q (use auto, direct, or daemon)", src)
	}
	return newRunner(Options{Source: src}).collect(ctx, src)
}

func newRunner(opts Options) *runner {
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	now := func() time.Time {
		if !opts.Now.IsZero() {
			return opts.Now
		}
		return time.Now().UTC()
	}
	return &runner{
		direct:     newDirectCollector(),
		dmn:        newDaemonCollector(daemon.ResolveSocketPath()),
		stderr:     stderr,
		now:        now,
		openOutput: defaultOpenOutput,
	}
}

// collect picks the collection path based on opts.Source. SourceAuto tries
// the daemon first; on any daemon failure it logs to stderr and falls back to
// the direct collector. SourceDaemon never falls back; if the socket is not
// reachable the user gets an actionable error.
func (r *runner) collect(ctx context.Context, src Source) ([]core.UsageSnapshot, Source, error) {
	switch src {
	case SourceDirect:
		snaps, err := r.direct.collect(ctx)
		return snaps, SourceDirect, err

	case SourceDaemon:
		snaps, err := r.dmn.collect(ctx)
		return snaps, SourceDaemon, err

	case SourceAuto:
		if r.dmn.available(ctx) {
			snaps, err := r.dmn.collect(ctx)
			if err == nil {
				return snaps, SourceDaemon, nil
			}
			fmt.Fprintf(r.stderr,
				"export: telemetry daemon read failed (%v); falling back to direct mode\n", err)
		}
		snaps, err := r.direct.collect(ctx)
		return snaps, SourceDirect, err
	}

	return nil, src, fmt.Errorf("export: unsupported source %q", src)
}

// defaultOpenOutput translates the user-facing output path into a writer.
// "-" means stdout (wrapped to satisfy io.WriteCloser without closing the
// underlying fd). Otherwise the parent directory is created with mkdir-p
// semantics and the file is opened with 0o600 to avoid leaking usage data to
// other users on the workstation.
func defaultOpenOutput(path string) (io.WriteCloser, error) {
	if path == "-" {
		return nopWriteCloser{w: os.Stdout}, nil
	}
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("export: creating output directory %s: %w", dir, err)
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("export: opening output %s: %w", path, err)
	}
	return f, nil
}

type nopWriteCloser struct{ w io.Writer }

func (n nopWriteCloser) Write(p []byte) (int, error) { return n.w.Write(p) }
func (n nopWriteCloser) Close() error                { return nil }
