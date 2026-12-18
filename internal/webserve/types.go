package webserve

import (
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/view"
)

const schemaVersion = "1"

// CatalogEntry is a display-name lookup for a registered provider.
type CatalogEntry struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Envelope is the JSON payload served at GET /api/v1/snapshots.
type Envelope struct {
	SchemaVersion          string               `json:"schema_version"`
	GeneratedAt            time.Time            `json:"generated_at"`
	AgentUsageVersion      string               `json:"agentusage_version"`
	Source                 string               `json:"source"`
	TimeWindow             string               `json:"time_window"`
	Theme                  string               `json:"theme"`
	RefreshIntervalSeconds int                  `json:"refresh_interval_seconds"`
	UsageMode              string               `json:"usage_mode"`
	TimeWindowLabel        string               `json:"time_window_label,omitempty"`
	OkCount                int                  `json:"ok_count"`
	WarnCount              int                  `json:"warn_count"`
	ErrCount               int                  `json:"err_count"`
	ProviderCount          int                  `json:"provider_count"`
	Catalog                []CatalogEntry       `json:"catalog"`
	ThemeTokens            ThemeTokens          `json:"theme_tokens"`
	AvailableThemes        []string             `json:"available_themes,omitempty"`
	Error                  string               `json:"error,omitempty"`
	Views                  []view.Account       `json:"views"`
	Snapshots              []core.UsageSnapshot `json:"snapshots"`
}

// ThemeTokens carries palette values for the browser dashboard.
type ThemeTokens struct {
	Name     string `json:"name"`
	Icon     string `json:"icon,omitempty"`
	Base     string `json:"base"`
	Mantle   string `json:"mantle"`
	Surface0 string `json:"surface0"`
	Surface1 string `json:"surface1"`
	Surface2 string `json:"surface2"`
	Text     string `json:"text"`
	Subtext  string `json:"subtext"`
	Dim      string `json:"dim"`
	Accent   string `json:"accent"`
	Blue     string `json:"blue"`
	Sapphire string `json:"sapphire"`
	Green    string `json:"green"`
	Yellow   string `json:"yellow"`
	Red      string `json:"red"`
	Peach    string `json:"peach"`
	Teal     string `json:"teal"`
	Lavender string `json:"lavender"`
	Mauve    string `json:"mauve"`
}

// Options configures a Server.
type Options struct {
	ListenAddr     string
	AuthToken      string
	Source         string // auto | direct | daemon | demo
	TimeWindow     string
	Theme          string
	UsageMode      string
	WarnThreshold  float64
	CritThreshold  float64
	RefreshSeconds int
	Version        string
	Demo           bool
	AllowPublic    bool
	BasePath       string // URL prefix, e.g. "/agentusage". Empty means "/".
	Config         *config.Config
	Collect        CollectFunc // optional override for tests
	Now            func() time.Time
}

// CollectFunc produces a snapshot envelope. Tests substitute a stub.
type CollectFunc func() (Envelope, error)
