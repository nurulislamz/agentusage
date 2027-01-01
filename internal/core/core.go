// Package core holds the types and small helpers every other package shares.
package core

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// AccountConfig is one provider account, from settings.json or detection.
type AccountConfig struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	Auth     string `json:"auth,omitempty"`     // "local", "oauth", "cli"
	Binary   string `json:"binary,omitempty"`   // CLI binary path
	BaseURL  string `json:"base_url,omitempty"` // replaces the provider's API URL

	// ProviderPaths overrides what detection finds: "config_dir", "auth_file".
	ProviderPaths map[string]string `json:"provider_paths,omitempty"`

	// Filled in by detection and never saved.
	Box       string `json:"-"` // name of the box profile, if it is one
	ConfigDir string `json:"-"` // the CLI's own settings folder
	AuthFile  string `json:"-"` // where the CLI keeps its sign-in
}

// Provider reads the quota of one AI tool.
type Provider struct {
	ID, Name string
	// Quotas lists the metrics the dashboards show, in order, as {key, title}.
	// Windows of one quota share its title.
	Quotas [][2]string
	// MinInterval is the least time between polls of one account.
	MinInterval time.Duration
	// Timeout is how long Fetch may take, if more than the usual 8 seconds.
	Timeout time.Duration
	// Fetch reads one account's quota; last is its previous reading. With an
	// error, the previous numbers stay on show next to the returned status
	// (ERROR if empty) and message (the error if empty).
	Fetch func(ctx context.Context, acct AccountConfig, last UsageSnapshot) (UsageSnapshot, error)
}

// RateLimited is wrapped by the error of a Fetch that was turned away for
// asking too often. Wait is how long the provider said to wait, if it did.
type RateLimited struct{ Wait time.Duration }

func (e *RateLimited) Error() string { return "rate limited" }

type Status string

const (
	StatusOK        Status = "OK"
	StatusNearLimit Status = "NEAR_LIMIT"
	StatusLimited   Status = "LIMITED"
	StatusAuth      Status = "AUTH_REQUIRED"
	StatusError     Status = "ERROR"
	StatusUnknown   Status = "UNKNOWN"
)

// Metric is one quota, nearly always a percentage with a Limit of 100.
type Metric struct {
	Limit  float64 `json:"limit"`
	Used   float64 `json:"used"`
	Unit   string  `json:"unit"`   // "%" or "credits"
	Window string  `json:"window"` // "5h", "7d", "monthly", ...
}

// Left is the part that isn't used.
func (m Metric) Left() float64 { return m.Limit - m.Used }

// UsageSnapshot is one reading of an account. It is never modified once stored.
type UsageSnapshot struct {
	ProviderID  string               `json:"provider_id"`
	AccountID   string               `json:"account_id"`
	Timestamp   time.Time            `json:"timestamp"` // when the numbers were read
	Status      Status               `json:"status"`
	Stale       bool                 `json:"stale,omitempty"` // later attempts to read them failed
	Metrics     map[string]Metric    `json:"metrics"`
	Resets      map[string]time.Time `json:"resets,omitempty"`
	Attributes  map[string]string    `json:"attributes,omitempty"`
	Diagnostics map[string]string    `json:"diagnostics,omitempty"`
	Message     string               `json:"message,omitempty"`
}

func NewUsageSnapshot(providerID, accountID string) UsageSnapshot {
	return UsageSnapshot{
		ProviderID:  providerID,
		AccountID:   accountID,
		Timestamp:   time.Now().UTC(),
		Metrics:     map[string]Metric{},
		Resets:      map[string]time.Time{},
		Attributes:  map[string]string{},
		Diagnostics: map[string]string{},
	}
}

// SetQuota records a quota window by the percentage left. A zero reset means
// it is unknown.
func (s *UsageSnapshot) SetQuota(key, window string, left float64, reset time.Time) {
	left = min(max(left, 0), 100)
	s.Metrics[key] = Metric{Limit: 100, Used: 100 - left, Unit: "%", Window: window}
	if !reset.IsZero() {
		s.Resets[key] = reset
	}
}

// SetAttribute records value unless it is empty.
func (s *UsageSnapshot) SetAttribute(key, value string) {
	if value != "" {
		s.Attributes[key] = value
	}
}

// Debug turns on Tracef: AGENTUSAGE_DEBUG=1 or `daemon --verbose`.
var Debug = os.Getenv("AGENTUSAGE_DEBUG") != ""

// Tracef logs a message when Debug is on.
func Tracef(format string, args ...any) {
	if Debug {
		log.Printf(format, args...)
	}
}

// WriteFileAtomic replaces path with data through a temp file in the same
// directory (created 0600) that is synced, then renamed into place, so
// readers never see a partial file. The directory is created when missing.
func WriteFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op once renamed
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Lock takes the exclusive lock on path, waiting until ctx ends for holders in
// this and other processes. Closing the returned file releases it.
func Lock(ctx context.Context, path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			return f, nil
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// FileExists reports whether path exists and is not a directory.
func FileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// FirstNonEmpty returns the first non-blank string from values (trimmed).
func FirstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
