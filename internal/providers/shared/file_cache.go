package shared

import (
	"time"
)

// FileSignature captures the (mtime, size) pair we use to detect whether a
// JSONL file has changed since we last parsed it. Providers that maintain
// per-file caches of parsed records (claude_code's jsonlCache and
// telemetryCache, codex's telemetryCache) all want the same invalidation
// rule: re-parse if mtime moved, re-parse if the file shrank, incremental-
// parse the suffix if it only grew.
//
// Use Stat to fetch a fresh signature. Compare with Equal to decide whether
// the cache is still valid for re-use as-is. Use Grew to decide whether an
// append-only incremental parse is sufficient.
type FileSignature struct {
	ModTime time.Time
	Size    int64
}
