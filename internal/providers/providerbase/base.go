package providerbase

import (
	"net/http"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

// Base centralizes provider metadata and dashboard configuration.
// Provider-specific packages embed this and implement only Fetch().
type Base struct {
	spec       core.ProviderSpec
	HTTPClient *http.Client
}

// Client returns the configured HTTP client, or a default client with a
// 30-second timeout if none was set.
func (b Base) Client() *http.Client {
	if b.HTTPClient != nil {
		return b.HTTPClient
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func New(spec core.ProviderSpec) Base {
	normalized := spec
	if normalized.ID == "" {
		normalized.ID = "unknown"
	}
	if normalized.Info.Name == "" {
		normalized.Info.Name = normalized.ID
	}
	if normalized.Setup.DocsURL == "" {
		normalized.Setup.DocsURL = normalized.Info.DocURL
	}

	return Base{spec: normalized}
}

func (b Base) ID() string {
	return b.spec.ID
}

func (b Base) Describe() core.ProviderInfo {
	return b.spec.Info
}

func (b Base) Spec() core.ProviderSpec {
	return b.spec
}

func (b Base) DashboardWidget() core.DashboardWidget {
	cfg := b.spec.Dashboard
	if cfg.IsZero() {
		cfg = core.DefaultDashboardWidget()
	}
	return cfg
}

type DashboardOption func(*core.DashboardWidget)

func DefaultDashboard(options ...DashboardOption) core.DashboardWidget {
	cfg := core.DefaultDashboardWidget()
	for _, opt := range options {
		if opt != nil {
			opt(&cfg)
		}
	}
	return cfg
}

func WithGaugePriority(keys ...string) DashboardOption {
	return func(cfg *core.DashboardWidget) {
		cfg.GaugePriority = keys
	}
}

func WithMetricLabels(labels map[string]string) DashboardOption {
	return func(cfg *core.DashboardWidget) {
		for k, v := range labels {
			cfg.MetricLabelOverrides[k] = v
		}
	}
}
