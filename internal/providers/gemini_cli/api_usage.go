package gemini_cli

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

func (p *Provider) fetchUsageFromAPI(ctx context.Context, snap *core.UsageSnapshot, creds oauthCreds, acct core.AccountConfig) error {
	accessToken, err := refreshAccessToken(ctx, creds.RefreshToken, tokenEndpoint, p.Client())
	if err != nil {
		snap.Status = core.StatusAuth
		snap.Message = "OAuth token refresh failed — run `gemini` to re-authenticate"
		return fmt.Errorf("token refresh: %w", err)
	}
	snap.Raw["oauth_status"] = "valid (refreshed)"

	projectID := cmp.Or(os.Getenv("GOOGLE_CLOUD_PROJECT"), os.Getenv("GOOGLE_CLOUD_PROJECT_ID"), acct.Hint("project_id", ""))
	loadResp, err := loadCodeAssistDetails(ctx, accessToken, projectID, codeAssistEndpoint, p.Client())
	if err != nil {
		return err
	}
	applyLoadCodeAssistMetadata(snap, loadResp)
	projectID = cmp.Or(projectID, loadResp.CloudAICompanionProject)
	if projectID == "" {
		return errors.New("could not determine project ID")
	}
	snap.Raw["project_id"] = projectID

	quota, err := retrieveUserQuota(ctx, accessToken, projectID, codeAssistEndpoint, p.Client())
	if err != nil {
		return err
	}
	snap.Raw["quota_api"] = fmt.Sprintf("ok (%d buckets, retrieveUserQuota)", len(quota.Buckets))
	snap.Raw["quota_api_method"] = "retrieveUserQuota"
	if len(quota.Buckets) > 0 {
		snap.Raw["quota_bucket_count"] = strconv.Itoa(len(quota.Buckets))
		_, worst := applyQuotaBuckets(snap, quota.Buckets)
		applyQuotaStatus(snap, worst)
	}
	return nil
}

func refreshAccessToken(ctx context.Context, refreshToken, endpoint string, client *http.Client) (string, error) {
	oauth, err := loadOAuthClient()
	if err != nil {
		return "", err
	}
	var resp struct {
		AccessToken string `json:"access_token"`
	}
	_, err = shared.Request(ctx, client, http.MethodPost, endpoint, "", nil, url.Values{
		"client_id":     {oauth.id},
		"client_secret": {oauth.secret},
		"refresh_token": {refreshToken},
		"grant_type":    {"refresh_token"},
	}, &resp)
	if err == nil && resp.AccessToken == "" {
		err = errors.New("empty access_token in refresh response")
	}
	return resp.AccessToken, err
}

func loadCodeAssistDetails(ctx context.Context, accessToken, projectID, baseURL string, client *http.Client) (*loadCodeAssistResponse, error) {
	metadata := map[string]string{"ideType": "IDE_UNSPECIFIED", "platform": "PLATFORM_UNSPECIFIED", "pluginType": "GEMINI"}
	body := map[string]any{"metadata": metadata}
	if projectID != "" {
		body["cloudaicompanionProject"] = projectID
		metadata["duetProject"] = projectID
	}
	resp := &loadCodeAssistResponse{}
	return resp, codeAssistPost(ctx, accessToken, "loadCodeAssist", body, baseURL, client, resp)
}

func retrieveUserQuota(ctx context.Context, accessToken, projectID, baseURL string, client *http.Client) (*retrieveUserQuotaResponse, error) {
	resp := &retrieveUserQuotaResponse{}
	return resp, codeAssistPost(ctx, accessToken, "retrieveUserQuota", map[string]string{"project": projectID}, baseURL, client, resp)
}

func codeAssistPost(ctx context.Context, accessToken, method string, body any, baseURL string, client *http.Client, out any) error {
	_, err := shared.Request(ctx, client, http.MethodPost, fmt.Sprintf("%s/%s:%s", baseURL, codeAssistAPIVersion, method), accessToken, nil, body, out)
	var httpErr *shared.HTTPError
	if errors.As(err, &httpErr) {
		return fmt.Errorf("%s: %w: %s", method, err, shared.Truncate(httpErr.Body, 200))
	}
	if err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	return nil
}

func formatWindow(d time.Duration) string {
	hours, minutes := int(d.Hours()), int(d.Minutes())%60
	switch {
	case d <= 0:
		return "expired"
	case hours >= 48:
		return fmt.Sprintf("~%dd", hours/24)
	case hours >= 24:
		return "~1 day"
	case hours == 0:
		return fmt.Sprintf("%dm", minutes)
	case minutes == 0:
		return fmt.Sprintf("%dh", hours)
	}
	return fmt.Sprintf("%dh%dm", hours, minutes)
}

// quotaAggregate is the most constrained bucket of one model and token type.
type quotaAggregate struct {
	modelID, tokenType string
	remaining          float64   // share, 0-1
	resetAt            time.Time // zero when unknown
}

func (q quotaAggregate) apply(snap *core.UsageSnapshot, key string) {
	window := "daily"
	if !q.resetAt.IsZero() {
		window = formatWindow(time.Until(q.resetAt))
		snap.Resets[key+"_reset"] = q.resetAt
	}
	snap.Metrics[key] = shared.Percent(q.remaining*100, window)
}

func applyLoadCodeAssistMetadata(snap *core.UsageSnapshot, resp *loadCodeAssistResponse) {
	names := make([]string, 0, len(resp.AllowedTiers))
	for _, tier := range resp.AllowedTiers {
		names = append(names, cmp.Or(tier.Name, tier.ID))
	}
	reasons := make([]string, 0, len(resp.IneligibleTiers))
	for _, tier := range resp.IneligibleTiers {
		reasons = append(reasons, cmp.Or(tier.ReasonMessage, tier.ReasonCode))
	}
	empty := func(s string) bool { return s == "" }
	shared.SetNonEmpty(snap.Raw, map[string]string{
		"gcp_managed":        strconv.FormatBool(resp.GCPManaged),
		"upgrade_uri":        resp.UpgradeSubscriptionURI,
		"upgrade_type":       resp.UpgradeSubscriptionType,
		"allowed_tier_names": strings.Join(slices.DeleteFunc(names, empty), ", "),
		"ineligible_reasons": strings.Join(slices.DeleteFunc(reasons, empty), " | "),
	})
	if tier := resp.CurrentTier; tier != nil {
		shared.SetNonEmpty(snap.Raw, map[string]string{
			"tier_id":           tier.ID,
			"tier_name":         tier.Name,
			"tier_description":  shared.Truncate(strings.TrimSpace(tier.Description), 200),
			"tier_uses_gcp_tos": strconv.FormatBool(tier.UsesGCPTOS),
			"tier_user_project": strconv.FormatBool(tier.UserDefinedCloudAICompanionProject),
		})
	}
	snap.Metrics["allowed_tiers"] = shared.Used(float64(len(resp.AllowedTiers)), "tiers", "current")
	snap.Metrics["ineligible_tiers"] = shared.Used(float64(len(resp.IneligibleTiers)), "tiers", "current")
}

// applyQuotaBuckets records the tightest live bucket per model and token
// type, plus the overall, Pro and Flash worst cases. It returns how many
// models it saw and the lowest share remaining.
func applyQuotaBuckets(snap *core.UsageSnapshot, buckets []bucketInfo) (models int, worst float64) {
	aggregates := make(map[string]quotaAggregate)
	expired := 0
	for _, bucket := range buckets {
		fraction, ok := bucketRemainingFraction(bucket)
		if !ok {
			continue
		}
		agg := quotaAggregate{
			modelID:   normalizeQuotaModelID(bucket.ModelID),
			tokenType: cmp.Or(strings.ToLower(strings.TrimSpace(bucket.TokenType)), "requests"),
			remaining: min(max(fraction, 0), 1),
		}
		if at, err := time.Parse(time.RFC3339, bucket.ResetTime); err == nil {
			if !at.After(time.Now()) {
				expired++
				continue
			}
			agg.resetAt = at
		}
		key := agg.modelID + "|" + agg.tokenType
		current, exists := aggregates[key]
		sooner := agg.remaining == current.remaining && !agg.resetAt.IsZero() &&
			(current.resetAt.IsZero() || agg.resetAt.Before(current.resetAt))
		if !exists || agg.remaining < current.remaining || sooner {
			aggregates[key] = agg
		}
	}
	if expired > 0 {
		snap.Raw["quota_expired_buckets_ignored"] = strconv.Itoa(expired)
	}
	if len(aggregates) == 0 {
		return 0, 1
	}

	tightest := make(map[string]quotaAggregate)
	modelWorst := make(map[string]float64)
	var summary []string
	for _, key := range slices.Sorted(maps.Keys(aggregates)) {
		agg := aggregates[key]
		agg.apply(snap, "quota_model_"+cmp.Or(shared.SanitizeMetricName(agg.modelID), "unknown")+"_"+cmp.Or(shared.SanitizeMetricName(agg.tokenType), "unknown"))
		summary = append(summary, fmt.Sprintf("%s %.1f%% used", agg.modelID, 100-agg.remaining*100))
		if prev, ok := modelWorst[agg.modelID]; !ok || agg.remaining < prev {
			modelWorst[agg.modelID] = agg.remaining
		}
		for metric, match := range map[string]string{"quota": "", "quota_pro": "pro", "quota_flash": "flash"} {
			current, ok := tightest[metric]
			if strings.Contains(strings.ToLower(agg.modelID), match) && (!ok || agg.remaining < current.remaining) {
				tightest[metric] = agg
			}
		}
	}
	for key, agg := range tightest {
		agg.apply(snap, key)
	}

	low, exhausted := 0, 0
	for _, fraction := range modelWorst {
		if fraction <= 0 {
			exhausted++
		}
		if fraction < shared.NearLimitFraction {
			low++
		}
	}
	snap.Raw["quota_models"] = strings.Join(summary[:min(len(summary), maxBreakdownRaw)], ", ")
	snap.Raw["quota_models_tracked"] = strconv.Itoa(len(modelWorst))
	snap.Metrics["quota_models_tracked"] = shared.Used(float64(len(modelWorst)), "models", "daily")
	snap.Metrics["quota_models_low"] = shared.Used(float64(low), "models", "daily")
	snap.Metrics["quota_models_exhausted"] = shared.Used(float64(exhausted), "models", "daily")
	return len(modelWorst), tightest["quota"].remaining
}

func normalizeQuotaModelID(modelID string) string {
	modelID = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(modelID), "models/"), "_vertex")
	return cmp.Or(modelID, "all_models")
}

// bucketRemainingFraction reads the share left, falling back to an amount
// written as "42%", "42/100", 0.42 or 42.
func bucketRemainingFraction(bucket bucketInfo) (float64, bool) {
	if bucket.RemainingFraction != nil {
		return *bucket.RemainingFraction, true
	}
	amount, isPercent := strings.CutSuffix(strings.TrimSpace(bucket.RemainingAmount), "%")
	numerator, denominator, isRatio := strings.Cut(amount, "/")
	value, err := strconv.ParseFloat(strings.TrimSpace(numerator), 64)
	if err != nil {
		return 0, false
	}
	switch {
	case isRatio:
		total, err := strconv.ParseFloat(strings.TrimSpace(denominator), 64)
		return value / total, err == nil && total > 0
	case isPercent || value > 1:
		return value / 100, true
	}
	return value, true
}

// applyQuotaStatus raises the status to match the share left, never lowers it.
func applyQuotaStatus(snap *core.UsageSnapshot, worst float64) {
	desired := shared.FractionStatus(worst)
	if snap.Status == core.StatusOK || (snap.Status == core.StatusNearLimit && desired == core.StatusLimited) {
		snap.Status = desired
	}
}

// oauthClient is the installed-application OAuth client Gemini CLI uses for
// `gemini auth login`. Refreshing that login's token has to use the same
// client. The values are public (Google ships them inside the CLI) but they
// are Google's, so we read them from the user's Gemini CLI install rather
// than copying them into this repository.
type oauthClient struct {
	id, secret string
}

var (
	oauthClientIDRe     = regexp.MustCompile(`OAUTH_CLIENT_ID\s*=\s*["']([0-9]+-[a-z0-9]+\.apps\.googleusercontent\.com)["']`)
	oauthClientSecretRe = regexp.MustCompile(`OAUTH_CLIENT_SECRET\s*=\s*["'](GOCSPX-[A-Za-z0-9_-]+)["']`)
	oauthClientMarker   = []byte("OAUTH_CLIENT_SECRET")

	errOAuthClientNotFound = errors.New("Gemini CLI OAuth client not found: install Gemini CLI (npm install -g @google/gemini-cli)")

	oauthClientMu     sync.Mutex
	cachedOAuthClient *oauthClient
)

// loadOAuthClient returns Gemini CLI's OAuth client. Tests replace it.
var loadOAuthClient = func() (oauthClient, error) {
	oauthClientMu.Lock()
	defer oauthClientMu.Unlock()
	if cachedOAuthClient != nil {
		return *cachedOAuthClient, nil
	}
	// Only a success is cached, so installing Gemini CLI later is picked up
	// by a long-running daemon.
	for _, dir := range geminiCLIPackageDirs() {
		if c, ok := findOAuthClientIn(dir); ok {
			cachedOAuthClient = &c
			return c, nil
		}
	}
	return oauthClient{}, errOAuthClientNotFound
}

// geminiCLIPackageDirs lists where the @google/gemini-cli npm package may be
// installed, starting from the `gemini` executable on PATH.
func geminiCLIPackageDirs() []string {
	var dirs []string
	seen := map[string]bool{}
	add := func(d string) {
		if d == "" || seen[d] {
			return
		}
		seen[d] = true
		if info, err := os.Stat(d); err == nil && info.IsDir() {
			dirs = append(dirs, d)
		}
	}

	if bin, err := exec.LookPath("gemini"); err == nil {
		// npm and nvm link the executable to
		// <prefix>/node_modules/@google/gemini-cli/bundle/gemini.js.
		if real, err := filepath.EvalSymlinks(bin); err == nil {
			for d := filepath.Dir(real); d != filepath.Dir(d); d = filepath.Dir(d) {
				if filepath.Base(d) == "gemini-cli" && filepath.Base(filepath.Dir(d)) == "@google" {
					add(d)
					break
				}
			}
		}
	}

	roots := []string{"/usr/local/lib/node_modules", "/usr/lib/node_modules"}
	if home, err := os.UserHomeDir(); err == nil {
		roots = append(roots,
			filepath.Join(home, ".npm-global", "lib", "node_modules"),
			filepath.Join(home, ".local", "lib", "node_modules"),
		)
	}
	for _, r := range roots {
		add(filepath.Join(r, "@google", "gemini-cli"))
	}
	return dirs
}

// findOAuthClientIn searches a Gemini CLI package for the JavaScript file
// that declares OAUTH_CLIENT_ID and OAUTH_CLIENT_SECRET. Current releases
// ship one esbuild bundle; older ones kept it in @google/gemini-cli-core.
func findOAuthClientIn(pkgDir string) (oauthClient, bool) {
	for _, sub := range []string{
		"bundle",
		"dist",
		filepath.Join("node_modules", "@google", "gemini-cli-core", "dist"),
	} {
		var found oauthClient
		var ok bool
		_ = filepath.WalkDir(filepath.Join(pkgDir, sub), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Ext(path) != ".js" {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil || !bytes.Contains(data, oauthClientMarker) {
				return nil
			}
			found, ok = parseOAuthClient(data)
			if ok {
				return fs.SkipAll
			}
			return nil
		})
		if ok {
			return found, true
		}
	}
	return oauthClient{}, false
}

func parseOAuthClient(src []byte) (oauthClient, bool) {
	id := oauthClientIDRe.FindSubmatch(src)
	secret := oauthClientSecretRe.FindSubmatch(src)
	if id == nil || secret == nil {
		return oauthClient{}, false
	}
	return oauthClient{id: string(id[1]), secret: string(secret[1])}, true
}
