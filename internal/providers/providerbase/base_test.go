package providerbase

import (
	"net/http"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

func TestNew_AppliesAPIKeyAuthDefaults(t *testing.T) {
	base := New(core.ProviderSpec{
		ID: "sample",
		Info: core.ProviderInfo{
			Name:   "Sample",
			DocURL: "https://example.com/docs",
		},
		Auth: core.ProviderAuthSpec{
			Type:      core.ProviderAuthTypeAPIKey,
			APIKeyEnv: "SAMPLE_API_KEY",
		},
	})

	spec := base.Spec()
	if spec.Setup.DocsURL != "https://example.com/docs" {
		t.Fatalf("setup docs = %q, want %q", spec.Setup.DocsURL, "https://example.com/docs")
	}
	// Auth metadata lives in Spec().Auth, not in DashboardWidget.
	if got := spec.Auth.APIKeyEnv; got != "SAMPLE_API_KEY" {
		t.Fatalf("spec auth APIKeyEnv = %q, want %q", got, "SAMPLE_API_KEY")
	}
}

func TestNew_DefaultsAndNormalization(t *testing.T) {
	tests := []struct {
		name        string
		spec        core.ProviderSpec
		wantID      string
		wantName    string
		wantDocsURL string
	}{
		{
			name:        "empty spec gets unknown id and defaults",
			spec:        core.ProviderSpec{},
			wantID:      "unknown",
			wantName:    "unknown",
			wantDocsURL: "",
		},
		{
			name: "spec with id only sets name to id",
			spec: core.ProviderSpec{
				ID: "custom-id",
			},
			wantID:      "custom-id",
			wantName:    "custom-id",
			wantDocsURL: "",
		},
		{
			name: "spec with info doc url populates setup docs url when empty",
			spec: core.ProviderSpec{
				ID: "test-prov",
				Info: core.ProviderInfo{
					Name:   "Test Provider",
					DocURL: "https://example.com/info-doc",
				},
			},
			wantID:      "test-prov",
			wantName:    "Test Provider",
			wantDocsURL: "https://example.com/info-doc",
		},
		{
			name: "explicit setup docs url takes precedence over info doc url",
			spec: core.ProviderSpec{
				ID: "test-prov",
				Info: core.ProviderInfo{
					Name:   "Test Provider",
					DocURL: "https://example.com/info-doc",
				},
				Setup: core.ProviderSetupSpec{
					DocsURL: "https://example.com/setup-doc",
				},
			},
			wantID:      "test-prov",
			wantName:    "Test Provider",
			wantDocsURL: "https://example.com/setup-doc",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := New(tt.spec)
			if got := b.ID(); got != tt.wantID {
				t.Errorf("ID() = %q, want %q", got, tt.wantID)
			}
			if got := b.Describe().Name; got != tt.wantName {
				t.Errorf("Describe().Name = %q, want %q", got, tt.wantName)
			}
			if got := b.Spec().Setup.DocsURL; got != tt.wantDocsURL {
				t.Errorf("Spec().Setup.DocsURL = %q, want %q", got, tt.wantDocsURL)
			}
		})
	}
}

func TestBase_Client(t *testing.T) {
	// 1. Default client when HTTPClient is nil
	bDefault := Base{}
	clientDefault := bDefault.Client()
	if clientDefault == nil {
		t.Fatal("Client() returned nil for default Base")
	}
	if clientDefault.Timeout != 30*time.Second {
		t.Errorf("default client timeout = %v, want %v", clientDefault.Timeout, 30*time.Second)
	}

	// 2. Custom client when explicitly set
	customClient := &http.Client{Timeout: 5 * time.Second}
	bCustom := Base{HTTPClient: customClient}
	if got := bCustom.Client(); got != customClient {
		t.Errorf("Client() = %v, want custom client %v", got, customClient)
	}
}

func TestBase_Concurrency(t *testing.T) {
	b := New(core.ProviderSpec{
		ID: "concurrent-prov",
		Info: core.ProviderInfo{
			Name:   "Concurrent",
			DocURL: "https://example.com",
		},
		Dashboard: DefaultDashboard(WithGaugePriority("quota")),
	})

	done := make(chan bool)
	for i := 0; i < 10; i++ {
		go func() {
			_ = b.ID()
			_ = b.Describe()
			_ = b.Spec()
			_ = b.Client()
			_ = b.DashboardWidget()
			done <- true
		}()
	}

	for i := 0; i < 10; i++ {
		<-done
	}
}

func TestBase_DashboardWidget(t *testing.T) {
	if New(core.ProviderSpec{ID: "test"}).DashboardWidget().IsZero() {
		t.Error("an unset widget should fall back to the default")
	}

	custom := DefaultDashboard(
		nil, // ignored
		WithGaugePriority("quota_weekly", "quota_5h"),
		WithMetricLabels(map[string]string{"quota_5h": "5h"}),
	)
	got := New(core.ProviderSpec{ID: "test", Dashboard: custom}).DashboardWidget()
	if len(got.GaugePriority) != 2 || got.GaugePriority[0] != "quota_weekly" {
		t.Errorf("GaugePriority = %v", got.GaugePriority)
	}
	if got.MetricLabelOverrides["quota_5h"] != "5h" {
		t.Errorf("MetricLabelOverrides = %v", got.MetricLabelOverrides)
	}
}
