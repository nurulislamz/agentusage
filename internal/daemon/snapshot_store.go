package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

const snapshotStoreVersion = 1

type snapshotFile struct {
	Version   int                           `json:"version"`
	UpdatedAt time.Time                     `json:"updated_at"`
	Snapshots map[string]core.UsageSnapshot `json:"snapshots"`
}

// SnapshotStore persists the latest UsageSnapshot per account in a single JSON file.
type SnapshotStore struct {
	path string
	mu   sync.Mutex
}

func NewSnapshotStore(path string) *SnapshotStore {
	return &SnapshotStore{path: path}
}

func (s *SnapshotStore) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

// Load reads the latest snapshots from disk. A missing file returns an empty map
// and nil error.
func (s *SnapshotStore) Load() (map[string]core.UsageSnapshot, error) {
	if s == nil || s.path == "" {
		return map[string]core.UsageSnapshot{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]core.UsageSnapshot{}, nil
		}
		return nil, fmt.Errorf("read snapshots file %s: %w", s.path, err)
	}
	var file snapshotFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("parse snapshots file %s: %w", s.path, err)
	}
	if file.Snapshots == nil {
		return map[string]core.UsageSnapshot{}, nil
	}
	return file.Snapshots, nil
}

// Save atomically writes the full snapshot map to disk with mode 0600.
func (s *SnapshotStore) Save(snapshots map[string]core.UsageSnapshot, updatedAt time.Time) error {
	if s == nil || s.path == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if snapshots == nil {
		snapshots = map[string]core.UsageSnapshot{}
	}
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	payload, err := json.MarshalIndent(snapshotFile{
		Version:   snapshotStoreVersion,
		UpdatedAt: updatedAt.UTC(),
		Snapshots: snapshots,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal snapshots file: %w", err)
	}
	payload = append(payload, '\n')

	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create snapshots dir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".snapshots-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp snapshots file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp snapshots file: %w", err)
	}
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp snapshots file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp snapshots file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp snapshots file: %w", err)
	}
	if err := os.Rename(tmpPath, s.path); err != nil {
		return fmt.Errorf("replace snapshots file %s: %w", s.path, err)
	}
	cleanup = false
	return nil
}
