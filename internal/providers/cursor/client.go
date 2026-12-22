package cursor

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

const (
	defaultCursorAPIBase = "https://api2.cursor.sh"
)

// errSessionExpired reports that Cursor rejected the stored session token.
var errSessionExpired = errors.New("cursor: session token rejected")

// Client talks to Cursor DashboardService over Connect JSON.
type Client struct {
	baseURL    string
	httpClient *http.Client
}

type planUsageBlock struct {
	AutoPercentUsed  *float64 `json:"autoPercentUsed"`
	APIPercentUsed   *float64 `json:"apiPercentUsed"`
	TotalPercentUsed *float64 `json:"totalPercentUsed"`
}

type periodUsageResponse struct {
	BillingCycleEnd     json.RawMessage `json:"billingCycleEnd"`
	PlanUsage           planUsageBlock  `json:"planUsage"`
	PlanPercentUsed     float64         `json:"planPercentUsed"`
	PlanAutoPercentUsed float64         `json:"planAutoPercentUsed"`
	PlanApiPercentUsed  float64         `json:"planApiPercentUsed"`
}

type planInfoBlock struct {
	PlanName        string          `json:"planName"`
	BillingCycleEnd json.RawMessage `json:"billingCycleEnd"`
}

type planInfoResponse struct {
	PlanInfo        planInfoBlock   `json:"planInfo"`
	PlanName        string          `json:"planName"`
	BillingCycleEnd json.RawMessage `json:"billingCycleEnd"`
}

type hardLimitResponse struct {
	NoUsageBasedAllowed *bool    `json:"noUsageBasedAllowed"`
	HardLimit           *float64 `json:"hardLimit"`
	HardLimitUSD        *float64 `json:"hardLimitUSD"`
}

type livePlanUsage struct {
	Included *float64
	Auto     *float64
	API      *float64
	ResetAt  time.Time
	PlanName string
	Ondemand string // "disabled", "enabled", or empty
}

func (c *Client) dashboardPOST(ctx context.Context, token, method string, dest any) error {
	_, err := shared.Request(ctx, c.httpClient, http.MethodPost, c.baseURL+"/aiserver.v1.DashboardService/"+method,
		token, map[string]string{"Connect-Protocol-Version": "1"}, struct{}{}, dest)
	var httpErr *shared.HTTPError
	if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusUnauthorized {
		return fmt.Errorf("%w: %s status 401", errSessionExpired, method)
	}
	if err != nil {
		return fmt.Errorf("cursor: %s: %w", method, err)
	}
	return nil
}

func (c *Client) fetchLivePlanUsage(ctx context.Context, token string) (livePlanUsage, error) {
	var period periodUsageResponse
	if err := c.dashboardPOST(ctx, token, "GetCurrentPeriodUsage", &period); err != nil {
		return livePlanUsage{}, err
	}
	out := livePlanFromPeriod(period)

	var plan planInfoResponse
	if c.dashboardPOST(ctx, token, "GetPlanInfo", &plan) == nil {
		out.PlanName = core.FirstNonEmpty(plan.PlanName, plan.PlanInfo.PlanName)
		for _, end := range []json.RawMessage{plan.BillingCycleEnd, plan.PlanInfo.BillingCycleEnd} {
			if out.ResetAt.IsZero() {
				out.ResetAt = parseFlexibleTime(end)
			}
		}
	}

	var hard hardLimitResponse
	if c.dashboardPOST(ctx, token, "GetHardLimit", &hard) == nil {
		zero := func(v *float64) bool { return v == nil || *v == 0 }
		switch {
		case hard.NoUsageBasedAllowed != nil && *hard.NoUsageBasedAllowed,
			hard.HardLimit != nil && zero(hard.HardLimit) && zero(hard.HardLimitUSD):
			out.Ondemand = "disabled"
		case hard.NoUsageBasedAllowed != nil || hard.HardLimit != nil || hard.HardLimitUSD != nil:
			out.Ondemand = "enabled"
		}
	}
	return out, nil
}

func livePlanFromPeriod(period periodUsageResponse) livePlanUsage {
	pick := func(v *float64, legacy float64) *float64 {
		if v == nil && legacy != 0 {
			return &legacy
		}
		return v
	}
	return livePlanUsage{
		ResetAt:  parseFlexibleTime(period.BillingCycleEnd),
		Included: pick(period.PlanUsage.TotalPercentUsed, period.PlanPercentUsed),
		Auto:     pick(period.PlanUsage.AutoPercentUsed, period.PlanAutoPercentUsed),
		API:      pick(period.PlanUsage.APIPercentUsed, period.PlanApiPercentUsed),
	}
}

// parseFlexibleTime accepts RFC 3339 or a unix time in seconds or
// milliseconds, either of them quoted or bare.
func parseFlexibleTime(raw json.RawMessage) time.Time {
	s := strings.TrimSpace(strings.Trim(strings.TrimSpace(string(raw)), `"`))
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC()
	}
	n, err := strconv.ParseFloat(s, 64)
	switch {
	case err != nil || n <= 0:
		return time.Time{}
	case n > 1_000_000_000_000:
		return time.UnixMilli(int64(n)).UTC()
	}
	return time.Unix(int64(n), 0).UTC()
}

func resolveCursorAccessToken(acct core.AccountConfig) string {
	if token := core.FirstNonEmpty(acct.Token, acct.Path("token", "")); token != "" {
		return token
	}
	for _, path := range authFileCandidates(acct) {
		var file struct {
			AccessToken string `json:"accessToken"`
		}
		if shared.ReadJSON(path, &file) && strings.TrimSpace(file.AccessToken) != "" {
			return strings.TrimSpace(file.AccessToken)
		}
	}
	return ""
}

func authFileCandidates(acct core.AccountConfig) []string {
	var out []string
	if path := strings.TrimSpace(acct.Path("auth_file", "")); path != "" {
		out = append(out, path)
	}
	configDir := strings.TrimSpace(acct.Path("config_dir", ""))
	if configDir != "" {
		out = append(out, filepath.Join(filepath.Dir(configDir), ".config", "cursor", "auth.json"))
	}
	if len(out) == 0 {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			out = append(out, filepath.Join(home, ".config", "cursor", "auth.json"))
		}
	}
	return out
}

func NewClient(baseURL string, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	return &Client{
		baseURL:    strings.TrimRight(cmp.Or(strings.TrimSpace(baseURL), defaultCursorAPIBase), "/"),
		httpClient: httpClient,
	}
}
