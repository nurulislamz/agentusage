package daemon

import (
	"errors"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

const APIVersion = "v1"

var errDaemonUnavailable = errors.New("daemon unavailable")

type Config struct {
	SnapshotsPath string
	SocketPath    string
	PollInterval  time.Duration
	Verbose       bool
}

type ReadModelAccount struct {
	AccountID  string `json:"account_id"`
	ProviderID string `json:"provider_id"`
}

type ReadModelRequest struct {
	Accounts []ReadModelAccount `json:"accounts,omitempty"`
	Refresh  bool               `json:"refresh,omitempty"`
}

type ReadModelResponse struct {
	Snapshots map[string]core.UsageSnapshot `json:"snapshots"`
}

type HealthResponse struct {
	Status           string `json:"status"`
	DaemonVersion    string `json:"daemon_version,omitempty"`
	APIVersion       string `json:"api_version,omitempty"`
	ProviderRegistry string `json:"provider_registry_hash,omitempty"`
}

// providerPollState tracks per-account latest snapshot and change detection state.
type providerPollState struct {
	lastFetchAt time.Time
	lastSnap    core.UsageSnapshot
	hasSnap     bool
}

type SnapshotFrame struct {
	Snapshots map[string]core.UsageSnapshot
}

type SnapshotHandler func(SnapshotFrame)

type DaemonStatus int

const (
	DaemonStatusUnknown      DaemonStatus = iota
	DaemonStatusConnecting                // attempting to reach daemon
	DaemonStatusNotInstalled              // service not installed
	DaemonStatusStarting                  // service installed, waiting for health
	DaemonStatusRunning                   // healthy and current
	DaemonStatusOutdated                  // healthy but wrong version
	DaemonStatusError                     // unrecoverable error
)

type DaemonState struct {
	Status      DaemonStatus
	Message     string
	InstallHint string
}

type StateHandler func(DaemonState)
