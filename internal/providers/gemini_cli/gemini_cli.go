package gemini_cli

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

const (
	tokenEndpoint = "https://oauth2.googleapis.com/token"

	codeAssistEndpoint   = "https://cloudcode-pa.googleapis.com"
	codeAssistAPIVersion = "v1internal"

	maxBreakdownRaw = 6
)

type Provider struct {
	shared.Base
}

func New() *Provider {
	return &Provider{
		Base: shared.NewBase(core.ProviderSpec{
			ID: "gemini_cli",
			Info: core.ProviderInfo{
				Name:         "Gemini CLI",
				Capabilities: []string{"oauth_status", "quota_api"},
				DocURL:       "https://github.com/google-gemini/gemini-cli",
			},
			Auth: core.ProviderAuthSpec{
				Type: core.ProviderAuthTypeOAuth,
			},
			Setup: core.ProviderSetupSpec{
				Quickstart: []string{
					"Install and authenticate Gemini CLI locally.",
					"Verify OAuth credentials are available in the Gemini CLI config directory.",
				},
			},
			Dashboard: shared.Dashboard([]string{"quota", "quota_pro", "quota_flash"}, map[string]string{
				"quota":                  "Usage (Worst Model)",
				"quota_pro":              "Pro Usage",
				"quota_flash":            "Flash Usage",
				"quota_models_tracked":   "Tracked Usage Models",
				"quota_models_low":       "Low Usage Models",
				"quota_models_exhausted": "Exhausted Usage Models",
			}),
		}),
	}
}

type oauthCreds struct {
	Scope        string `json:"scope"`
	ExpiryDate   int64  `json:"expiry_date"` // Unix millis
	RefreshToken string `json:"refresh_token"`
}

type geminiSettings struct {
	Security struct {
		Auth struct {
			SelectedType string `json:"selectedType"`
		} `json:"auth"`
	} `json:"security"`
	General struct {
		PreviewFeatures bool `json:"previewFeatures"`
	} `json:"general"`
	Experimental struct {
		Plan bool `json:"plan"`
	} `json:"experimental"`
}

type loadCodeAssistResponse struct {
	CurrentTier             *geminiTierInfo        `json:"currentTier,omitempty"`
	AllowedTiers            []geminiTierInfo       `json:"allowedTiers,omitempty"`
	IneligibleTiers         []geminiIneligibleTier `json:"ineligibleTiers,omitempty"`
	CloudAICompanionProject string                 `json:"cloudaicompanionProject,omitempty"`
	GCPManaged              bool                   `json:"gcpManaged,omitempty"`
	UpgradeSubscriptionURI  string                 `json:"upgradeSubscriptionUri,omitempty"`
	UpgradeSubscriptionType string                 `json:"upgradeSubscriptionType,omitempty"`
}

type geminiTierInfo struct {
	ID                                 string `json:"id,omitempty"`
	Name                               string `json:"name,omitempty"`
	Description                        string `json:"description,omitempty"`
	UserDefinedCloudAICompanionProject bool   `json:"userDefinedCloudaicompanionProject,omitempty"`
	UsesGCPTOS                         bool   `json:"usesGcpTos,omitempty"`
}

type geminiIneligibleTier struct {
	ReasonCode    string `json:"reasonCode,omitempty"`
	ReasonMessage string `json:"reasonMessage,omitempty"`
}

type retrieveUserQuotaResponse struct {
	Buckets []bucketInfo `json:"buckets,omitempty"`
}

type bucketInfo struct {
	RemainingAmount   string   `json:"remainingAmount,omitempty"`
	RemainingFraction *float64 `json:"remainingFraction,omitempty"`
	ResetTime         string   `json:"resetTime,omitempty"` // ISO-8601
	TokenType         string   `json:"tokenType,omitempty"`
	ModelID           string   `json:"modelId,omitempty"`
}

type geminiChatMessage struct {
	Type    string          `json:"type"`
	Content json.RawMessage `json:"content"`
}

// HasChanged reports whether Gemini CLI's local data files have been modified since the given time.
func (p *Provider) HasChanged(acct core.AccountConfig, since time.Time) (bool, error) {
	dir := shared.ConfigDir(acct, ".gemini")
	return dir == "" || shared.AnyPathModifiedAfter([]string{
		filepath.Join(dir, "settings.json"),
		filepath.Join(dir, "oauth_creds.json"),
		filepath.Join(dir, "tmp"),
	}, since), nil
}

func (p *Provider) Fetch(ctx context.Context, acct core.AccountConfig) (core.UsageSnapshot, error) {
	snap := core.NewUsageSnapshot(p.ID(), acct.ID)
	snap.Status = core.StatusOK
	configDir := shared.ConfigDir(acct, ".gemini")
	if configDir == "" {
		snap.Status = core.StatusError
		snap.Message = "Cannot determine Gemini CLI config directory"
		return snap, nil
	}

	var creds oauthCreds
	hasData := shared.ReadJSON(filepath.Join(configDir, "oauth_creds.json"), &creds)
	if creds.ExpiryDate > 0 {
		expiry := time.UnixMilli(creds.ExpiryDate)
		switch {
		case time.Now().Before(expiry):
			snap.Raw["oauth_status"] = "valid"
			snap.Raw["oauth_expires"] = expiry.Format(time.RFC3339)
		case creds.RefreshToken != "":
			snap.Raw["oauth_status"] = "expired (will refresh)"
		default:
			snap.Raw["oauth_status"] = "expired"
			snap.Raw["oauth_expired_at"] = expiry.Format(time.RFC3339)
			snap.Status = core.StatusAuth
			snap.Message = "OAuth token expired — run `gemini` to re-authenticate"
		}
	}

	var accounts struct {
		Active string `json:"active"`
	}
	hasData = shared.ReadJSON(filepath.Join(configDir, "google_accounts.json"), &accounts) || hasData
	var settings geminiSettings
	hasData = shared.ReadJSON(filepath.Join(configDir, "settings.json"), &settings) || hasData
	if settings.Experimental.Plan {
		snap.Raw["plan_mode"] = "enabled"
	}
	if settings.General.PreviewFeatures {
		snap.Raw["preview_features"] = "enabled"
	}
	installID, _ := os.ReadFile(filepath.Join(configDir, "installation_id"))
	shared.SetNonEmpty(snap.Raw, map[string]string{
		"oauth_scope":     creds.Scope,
		"account_email":   cmp.Or(accounts.Active, acct.Hint("email", "")),
		"auth_type":       settings.Security.Auth.SelectedType,
		"installation_id": strings.TrimSpace(string(installID)),
	})

	sessions, err := p.readLocalQuotaLimitFallback(filepath.Join(configDir, "tmp"), &snap)
	if err != nil {
		snap.Raw["session_usage_error"] = err.Error()
	}
	hasData = hasData || sessions > 0

	binary := cmp.Or(acct.Binary, "gemini")
	if path, err := exec.LookPath(binary); err == nil {
		snap.Raw["binary"] = path
		if out, err := exec.CommandContext(ctx, binary, "--version").Output(); err == nil {
			shared.SetNonEmpty(snap.Raw, map[string]string{"cli_version": strings.TrimSpace(string(out))})
		}
	}

	if creds.RefreshToken == "" {
		snap.Raw["quota_api"] = "skipped (no refresh token)"
	} else if err := p.fetchUsageFromAPI(ctx, &snap, creds, acct); err != nil {
		log.Printf("[gemini_cli] quota API error: %v", err)
		snap.Raw["quota_api_error"] = err.Error()
	}

	switch email := snap.Raw["account_email"]; {
	case !hasData:
		snap.Status = core.StatusError
		snap.Message = "No Gemini CLI data found"
	case snap.Message != "":
	case email != "":
		snap.Message = fmt.Sprintf("Gemini CLI (%s)", email)
	default:
		snap.Message = "Gemini CLI local data"
	}
	return snap, nil
}
