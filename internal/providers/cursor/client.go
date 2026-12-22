package cursor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

const (
	defaultCursorAPIBase = "https://api2.cursor.sh"
	livePlanCacheTTL     = 45 * time.Second
)

// errSessionExpired reports that Cursor rejected the stored session token.
var errSessionExpired = errors.New("cursor: session token rejected")

// Client talks to Cursor DashboardService over Connect JSON.
type Client struct {
	baseURL    string
	httpClient *http.Client

	cacheMu    sync.Mutex
	cacheToken string
	cache      livePlanUsage
	cacheAt    time.Time
}

func NewClient(baseURL string, httpClient *http.Client) *Client {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = defaultCursorAPIBase
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	return &Client{
		baseURL:    strings.TrimRight(baseURL, "/"),
		httpClient: httpClient,
	}
}

type planUsageBlock struct {
	AutoPercentUsed  *float64 `json:"autoPercentUsed"`
	APIPercentUsed   *float64 `json:"apiPercentUsed"`
	TotalPercentUsed *float64 `json:"totalPercentUsed"`
}

type periodUsageResponse struct {
	BillingCycleEnd     json.RawMessage `json:"billingCycleEnd"`
	PlanUsage           *planUsageBlock `json:"planUsage"`
	PlanPercentUsed     float64         `json:"planPercentUsed"`
	PlanAutoPercentUsed float64         `json:"planAutoPercentUsed"`
	PlanApiPercentUsed  float64         `json:"planApiPercentUsed"`
}

type planInfoBlock struct {
	PlanName        string          `json:"planName"`
	BillingCycleEnd json.RawMessage `json:"billingCycleEnd"`
}

type planInfoResponse struct {
	PlanInfo        *planInfoBlock  `json:"planInfo"`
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
	url := fmt.Sprintf("%s/aiserver.v1.DashboardService/%s", c.baseURL, method)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader([]byte("{}")))
	if err != nil {
		return fmt.Errorf("cursor: create %s request: %w", method, err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("cursor: request %s: %w", method, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("cursor: read %s body: %w", method, err)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return fmt.Errorf("%w: %s status %d", errSessionExpired, method, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("cursor: %s status %d", method, resp.StatusCode)
	}
	if err := json.Unmarshal(body, dest); err != nil {
		return fmt.Errorf("cursor: decode %s: %w", method, err)
	}
	return nil
}

func (c *Client) fetchLivePlanUsage(ctx context.Context, token string) (livePlanUsage, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return livePlanUsage{}, fmt.Errorf("cursor: missing session token")
	}
	c.cacheMu.Lock()
	if c.cacheToken == token && !c.cacheAt.IsZero() && time.Since(c.cacheAt) < livePlanCacheTTL {
		out := c.cache
		c.cacheMu.Unlock()
		return out, nil
	}
	c.cacheMu.Unlock()

	var period periodUsageResponse
	if err := c.dashboardPOST(ctx, token, "GetCurrentPeriodUsage", &period); err != nil {
		return livePlanUsage{}, err
	}
	out := livePlanFromPeriod(period)

	var plan planInfoResponse
	if err := c.dashboardPOST(ctx, token, "GetPlanInfo", &plan); err == nil {
		name := strings.TrimSpace(plan.PlanName)
		cycleEnd := plan.BillingCycleEnd
		if plan.PlanInfo != nil {
			if name == "" {
				name = strings.TrimSpace(plan.PlanInfo.PlanName)
			}
			if len(bytes.TrimSpace(cycleEnd)) == 0 {
				cycleEnd = plan.PlanInfo.BillingCycleEnd
			}
		}
		if name != "" {
			out.PlanName = name
		}
		if out.ResetAt.IsZero() {
			out.ResetAt = parseFlexibleTime(cycleEnd)
		}
	}

	var hard hardLimitResponse
	if err := c.dashboardPOST(ctx, token, "GetHardLimit", &hard); err == nil {
		switch {
		case hard.NoUsageBasedAllowed != nil && *hard.NoUsageBasedAllowed:
			out.Ondemand = "disabled"
		case hard.HardLimit != nil && *hard.HardLimit == 0 && (hard.HardLimitUSD == nil || *hard.HardLimitUSD == 0):
			out.Ondemand = "disabled"
		case hard.NoUsageBasedAllowed != nil || hard.HardLimit != nil || hard.HardLimitUSD != nil:
			out.Ondemand = "enabled"
		}
	}
	c.cacheMu.Lock()
	c.cacheToken = token
	c.cache = out
	c.cacheAt = time.Now()
	c.cacheMu.Unlock()
	return out, nil
}

func livePlanFromPeriod(period periodUsageResponse) livePlanUsage {
	out := livePlanUsage{ResetAt: parseFlexibleTime(period.BillingCycleEnd)}
	if period.PlanUsage != nil {
		out.Included = period.PlanUsage.TotalPercentUsed
		out.Auto = period.PlanUsage.AutoPercentUsed
		out.API = period.PlanUsage.APIPercentUsed
	}
	if out.Included == nil && period.PlanPercentUsed != 0 {
		v := period.PlanPercentUsed
		out.Included = &v
	}
	if out.Auto == nil && period.PlanAutoPercentUsed != 0 {
		v := period.PlanAutoPercentUsed
		out.Auto = &v
	}
	if out.API == nil && period.PlanApiPercentUsed != 0 {
		v := period.PlanApiPercentUsed
		out.API = &v
	}
	return out
}

func parseFlexibleTime(raw json.RawMessage) time.Time {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return time.Time{}
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			return time.Time{}
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.UTC()
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UTC()
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return unixMaybeMillis(n)
		}
	}
	var n float64
	if json.Unmarshal(raw, &n) == nil && n > 0 {
		return unixMaybeMillis(int64(n))
	}
	return time.Time{}
}

func unixMaybeMillis(n int64) time.Time {
	if n > 1_000_000_000_000 {
		return time.UnixMilli(n).UTC()
	}
	return time.Unix(n, 0).UTC()
}

// LocalAuthInfo is leftover metadata from a Cursor login. Live plan fetches
// fill email and membership from the dashboard API when this is empty.
type LocalAuthInfo struct {
	Email          string
	MembershipType string
}

type authJSONFile struct {
	AccessToken string `json:"accessToken"`
}

func resolveCursorAccessToken(acct core.AccountConfig) (string, LocalAuthInfo) {
	var auth LocalAuthInfo
	token := strings.TrimSpace(acct.Token)
	if token == "" {
		token = strings.TrimSpace(acct.Path("token", ""))
	}
	if token == "" {
		for _, path := range authFileCandidates(acct) {
			if t := readAuthJSONToken(path); t != "" {
				token = t
				break
			}
		}
	}
	return token, auth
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

func readAuthJSONToken(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var file authJSONFile
	if err := json.Unmarshal(data, &file); err != nil {
		return ""
	}
	return strings.TrimSpace(file.AccessToken)
}
