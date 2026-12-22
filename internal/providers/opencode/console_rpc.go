package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

const (
	consoleBaseURL = "https://opencode.ai"

	// rpcBillingInfoID is the SolidStart server function queryBillingInfo.
	// The ID is a content hash that changes when the backend is redeployed;
	// this one was captured 2026-04-30.
	rpcBillingInfoID = "c83b78a614689c38ebee981f9b39a8b377716db85c1fd7dbab604adc02d3313d"
)

// ConsoleClient reads the OpenCode console with a session cookie. The cookie
// is a credential and is never logged.
type ConsoleClient struct {
	httpClient         *http.Client
	baseURL            string // tests override it
	Cookie, CookieName string
	WorkspaceID        string
}

func NewConsoleClient(cookieValue, cookieName, workspaceID string) *ConsoleClient {
	return &ConsoleClient{
		httpClient:  &http.Client{Timeout: 15 * time.Second},
		baseURL:     consoleBaseURL,
		Cookie:      cookieValue,
		CookieName:  cookieName,
		WorkspaceID: workspaceID,
	}
}

// get fetches a console path. fnID names the server function for /_server
// calls and is empty for pages.
func (c *ConsoleClient) get(ctx context.Context, client *http.Client, path, fnID string) ([]byte, http.Header, error) {
	if c.Cookie == "" || c.CookieName == "" {
		return nil, nil, errors.New("console: missing session cookie")
	}
	headers := map[string]string{
		"Accept":     "*/*",
		"User-Agent": "agentusage/console-client",
		"Cookie":     (&http.Cookie{Name: c.CookieName, Value: c.Cookie}).String(),
	}
	if fnID != "" {
		headers["x-server-id"] = fnID
		headers["x-server-instance"] = "agentusage"
	}
	var body []byte
	header, err := shared.Request(ctx, client, http.MethodGet, c.baseURL+path, "", headers, nil, &body)
	if err != nil {
		err = fmt.Errorf("console: %w", err)
	}
	return body, header, err
}

var workspaceRedirectRE = regexp.MustCompile(`/workspace/([^/?#]+)`)

// DiscoverWorkspaceID resolves the user's last-seen workspace from the
// redirect the OpenCode console answers `/auth` with.
func (c *ConsoleClient) DiscoverWorkspaceID(ctx context.Context) (string, error) {
	client := *c.httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	_, header, err := c.get(ctx, &client, "/auth", "")
	location := header.Get("Location")
	if m := workspaceRedirectRE.FindStringSubmatch(location); m != nil {
		return m[1], nil
	}
	if err != nil && location == "" {
		return "", err
	}
	return "", fmt.Errorf("console: workspace redirect missing id (%s)", location)
}

// usageWindow is one quota window of the Go usage page. UsagePercent is nil
// when the page lacks it, since 0 is a legitimate reading.
type usageWindow struct {
	UsagePercent *float64 `json:"usagePercent"`
	ResetInSec   float64  `json:"resetInSec"`
}

// usageWindows ties each window's metric to its names in the two sources.
var usageWindows = []struct{ metric, apiField, pageField, window string }{
	{"rolling_usage", "rolling", "rollingUsage", "rolling-5h"},
	{"weekly_usage", "weekly", "weeklyUsage", "7d"},
	{"monthly_usage_pct", "monthly", "monthlyUsage", "month"},
}

// BillingInfo is the console's billing state. Amounts are in 1e-8 USD.
type BillingInfo struct {
	PaymentMethodType  string   `json:"paymentMethodType"`
	PaymentMethodLast4 string   `json:"paymentMethodLast4"`
	Balance            float64  `json:"balance"`
	MonthlyLimit       *float64 `json:"monthlyLimit"`
	MonthlyUsage       float64  `json:"monthlyUsage"`
	ReloadAmount       float64  `json:"reloadAmount"`
	ReloadTrigger      float64  `json:"reloadTrigger"`
	SubscriptionPlan   string   `json:"subscriptionPlan"`
	SubscriptionID     any      `json:"subscriptionID"`
}

// FetchGoUsagePage reads billing and the quota windows (keyed by metric) from
// the Seroval script embedded in the workspace's Go usage page. The page is
// more reliable than the RPC, whose ID rotates.
func (c *ConsoleClient) FetchGoUsagePage(ctx context.Context) (map[string]usageWindow, BillingInfo, error) {
	body, _, err := c.get(ctx, c.httpClient, "/workspace/"+c.WorkspaceID+"/go", "")
	if err != nil {
		return nil, BillingInfo{}, err
	}
	html := string(body)
	if shared.ContainsAny(strings.ToLower(html), "sign in", "login", "auth/authorize") {
		return nil, BillingInfo{}, fmt.Errorf("console: signed out: %w", &shared.HTTPError{StatusCode: http.StatusUnauthorized})
	}
	windows, billing := parseGoUsagePageHTML(html)
	return windows, billing, nil
}

var (
	pageScriptRE  = regexp.MustCompile(`self\.\$R=self\.\$R\|\|\[\].*`)
	pageBillingRE = regexp.MustCompile(`billing\.get\["[^"]*"\].*?\$R\[\d+\]=(\{)[^}]`)
)

func parseGoUsagePageHTML(html string) (map[string]usageWindow, BillingInfo) {
	script := pageScriptRE.FindString(html)
	// decode reads the object literal that starts at re's capture group. One
	// that can't be read counts as absent.
	decode := func(re *regexp.Regexp, out any) {
		if m := re.FindStringSubmatchIndex(script); m != nil {
			_ = decodeSerovalValue(script[m[2]:], out)
		}
	}
	var billing BillingInfo
	decode(pageBillingRE, &billing)
	windows := make(map[string]usageWindow)
	for _, w := range usageWindows {
		var usage usageWindow
		decode(regexp.MustCompile(w.pageField+`:\$R\[\d+\]=(\{)[^}]`), &usage)
		if usage.UsagePercent != nil {
			windows[w.metric] = usage
		}
	}
	return windows, billing
}

// QueryBillingInfo returns the user's billing state from the console RPC.
func (c *ConsoleClient) QueryBillingInfo(ctx context.Context) (billing BillingInfo, err error) {
	if c.WorkspaceID == "" {
		return billing, errors.New("console: workspace ID required")
	}
	workspace, err := json.Marshal(c.WorkspaceID)
	if err != nil {
		return billing, err
	}
	// Seroval's encoding of the argument list [workspaceID].
	args := fmt.Sprintf(`{"t":{"t":9,"i":0,"l":1,"a":[{"t":1,"s":%s}],"o":0},"f":31,"m":[]}`, workspace)
	body, _, err := c.get(ctx, c.httpClient, "/_server?id="+rpcBillingInfoID+"&args="+url.QueryEscape(args), rpcBillingInfoID)
	if err != nil {
		return billing, err
	}
	err = parseSeroval(body, &billing)
	return billing, err
}

// SolidStart server functions answer with Seroval-encoded JS, not JSON:
//
//	;0x0000021c;((self.$R=self.$R||{})["server-fn:3"]=[],($R=>$R[0]={
//	  customerID:null,balance:0,liteEnabled:!0,
//	  timeMonthlyUsageUpdated:$R[1]=new Date("2026-04-30..."),...
//	})($R["server-fn:3"]))
//
// `$R[N]=<value>` defines slot N in place and a bare `$R[N]` reads it. This is
// no complete JS parser: it covers the shapes seen in real responses and fails
// on anything else rather than misreading it.
var (
	wrapperRE      = regexp.MustCompile(`(?s)^\s*;0x[0-9a-fA-F]+;\(\(self\.\$R=self\.\$R\|\|\{\}\)\["server-fn:\d+"\]=\[\],\(\$R=>(.+)\)\(\$R\["server-fn:\d+"\]\)\)\s*$`)
	dateRE         = regexp.MustCompile(`new\s+Date\(("[^"]*")\)`)
	inlineAssignRE = regexp.MustCompile(`\$R\[(\d+)\]=`)
	refRE          = regexp.MustCompile(`\$R\[(\d+)\]`)
	bareKeyRE      = regexp.MustCompile(`([{,])\s*([A-Za-z_$][A-Za-z0-9_$]*)\s*:`)
	jsBools        = strings.NewReplacer("!0", "true", "!1", "false")
)

// parseSeroval decodes a `/_server` response body into out.
func parseSeroval(body []byte, out any) error {
	m := wrapperRE.FindSubmatch(body)
	if m == nil {
		return errors.New("seroval: response body doesn't match expected wrapper")
	}
	return decodeSerovalValue(string(m[1]), out)
}

// decodeSerovalValue rewrites the first value in src to JSON and decodes it.
// Dates become strings.
func decodeSerovalValue(src string, out any) error {
	end, err := scanLiteralEnd(src, 0)
	if err != nil {
		return err
	}
	src = src[:end]
	slots := make(map[string]string)
	for loc := inlineAssignRE.FindStringSubmatchIndex(src); loc != nil; loc = inlineAssignRE.FindStringSubmatchIndex(src) {
		end, err := scanLiteralEnd(src, loc[1])
		if err != nil {
			return err
		}
		slots[src[loc[2]:loc[3]]] = src[loc[1]:end]
		src = src[:loc[0]] + src[loc[1]:]
	}
	for range 3 { // slots may refer to slots; real data nests less than this
		src = refRE.ReplaceAllStringFunc(src, func(ref string) string {
			if v, ok := slots[refRE.FindStringSubmatch(ref)[1]]; ok {
				return v
			}
			return "null"
		})
	}
	src = dateRE.ReplaceAllString(jsBools.Replace(src), "$1")
	src = bareKeyRE.ReplaceAllString(src, `$1"$2":`)
	if err := json.Unmarshal([]byte(src), out); err != nil {
		return fmt.Errorf("seroval: parse normalized json: %w", err)
	}
	return nil
}

// scanLiteralEnd returns where the JS literal starting at start ends: after
// its own closing bracket, or before a top-level comma or the parent's
// closing bracket.
func scanLiteralEnd(src string, start int) (int, error) {
	depth := 0
	inString := false
	for i := start; i < len(src); i++ {
		switch c := src[i]; {
		case inString:
			if c == '\\' {
				i++
			} else if c == '"' {
				inString = false
			}
		case c == '"':
			inString = true
		case strings.IndexByte("{[(", c) >= 0:
			depth++
		case strings.IndexByte("}])", c) >= 0:
			if depth == 0 {
				return i, nil
			}
			if depth--; depth == 0 && !strings.HasPrefix(src[i+1:], "=") {
				return i + 1, nil
			}
		case c == ',' && depth == 0:
			return i, nil
		}
	}
	if depth > 0 {
		return 0, fmt.Errorf("seroval: unterminated literal starting at offset %d", start)
	}
	return len(src), nil
}
