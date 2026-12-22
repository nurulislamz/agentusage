package gemini_cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	client := p.Client()
	accessToken, err := refreshAccessToken(ctx, creds.RefreshToken, client)
	if err != nil {
		snap.Status = core.StatusAuth
		snap.Message = "OAuth token refresh failed — run `gemini` to re-authenticate"
		return fmt.Errorf("token refresh: %w", err)
	}
	snap.Raw["oauth_status"] = "valid (refreshed)"

	projectID := ""
	if v := os.Getenv("GOOGLE_CLOUD_PROJECT"); v != "" {
		projectID = v
	} else if v := os.Getenv("GOOGLE_CLOUD_PROJECT_ID"); v != "" {
		projectID = v
	}
	if projectID == "" {
		projectID = acct.Hint("project_id", "")
	}

	loadResp, err := loadCodeAssistDetails(ctx, accessToken, projectID, client)
	if err != nil {
		return fmt.Errorf("loadCodeAssist: %w", err)
	}
	if loadResp != nil {
		applyLoadCodeAssistMetadata(snap, loadResp)
		if projectID == "" {
			projectID = loadResp.CloudAICompanionProject
		}
	}

	if projectID == "" {
		return fmt.Errorf("could not determine project ID")
	}
	snap.Raw["project_id"] = projectID

	quota, method, err := retrieveUserQuota(ctx, accessToken, projectID, client)
	if err != nil {
		return fmt.Errorf("retrieveUserQuota: %w", err)
	}

	if len(quota.Buckets) == 0 {
		snap.Raw["quota_api"] = fmt.Sprintf("ok (0 buckets, %s)", method)
		snap.Raw["quota_api_method"] = method
		return nil
	}

	snap.Raw["quota_api"] = fmt.Sprintf("ok (%d buckets, %s)", len(quota.Buckets), method)
	snap.Raw["quota_api_method"] = method
	snap.Raw["quota_bucket_count"] = fmt.Sprintf("%d", len(quota.Buckets))

	result := applyQuotaBuckets(snap, quota.Buckets)
	applyQuotaStatus(snap, result.worstFraction)

	return nil
}

func refreshAccessToken(ctx context.Context, refreshToken string, client *http.Client) (string, error) {
	return refreshAccessTokenWithEndpoint(ctx, refreshToken, tokenEndpoint, client)
}

func refreshAccessTokenWithEndpoint(ctx context.Context, refreshToken, endpoint string, client *http.Client) (string, error) {
	oauth, err := loadOAuthClient()
	if err != nil {
		return "", err
	}
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	data := url.Values{
		"client_id":     {oauth.id},
		"client_secret": {oauth.secret},
		"refresh_token": {refreshToken},
		"grant_type":    {"refresh_token"},
	}

	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, strings.NewReader(data.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token refresh HTTP %d: %s", resp.StatusCode, string(body))
	}

	var tokenResp tokenRefreshResponse
	if err := json.Unmarshal(body, &tokenResp); err != nil {
		return "", fmt.Errorf("parse token response: %w", err)
	}
	if tokenResp.AccessToken == "" {
		return "", fmt.Errorf("empty access_token in refresh response")
	}

	return tokenResp.AccessToken, nil
}

func loadCodeAssistDetails(ctx context.Context, accessToken, existingProjectID string, client *http.Client) (*loadCodeAssistResponse, error) {
	return loadCodeAssistDetailsWithEndpoint(ctx, accessToken, existingProjectID, codeAssistEndpoint, client)
}

func loadCodeAssistDetailsWithEndpoint(ctx context.Context, accessToken, existingProjectID, baseURL string, client *http.Client) (*loadCodeAssistResponse, error) {
	reqBody := loadCodeAssistRequest{
		CloudAICompanionProject: existingProjectID,
		Metadata: clientMetadata{
			IDEType:    "IDE_UNSPECIFIED",
			Platform:   "PLATFORM_UNSPECIFIED",
			PluginType: "GEMINI",
			Project:    existingProjectID,
		},
	}

	respBody, err := codeAssistPostWithEndpoint(ctx, accessToken, "loadCodeAssist", reqBody, baseURL, client)
	if err != nil {
		return nil, err
	}

	var resp loadCodeAssistResponse
	if err := json.Unmarshal(respBody, &resp); err != nil {
		return nil, fmt.Errorf("parse loadCodeAssist response: %w", err)
	}

	return &resp, nil
}

func retrieveUserQuota(ctx context.Context, accessToken, projectID string, client *http.Client) (*retrieveUserQuotaResponse, string, error) {
	return retrieveUserQuotaWithEndpoint(ctx, accessToken, projectID, codeAssistEndpoint, client)
}

func retrieveUserQuotaWithEndpoint(ctx context.Context, accessToken, projectID, baseURL string, client *http.Client) (*retrieveUserQuotaResponse, string, error) {
	reqBody := retrieveUserQuotaRequest{
		Project: projectID,
	}

	respBody, err := codeAssistPostWithEndpoint(ctx, accessToken, "retrieveUserQuota", reqBody, baseURL, client)
	if err != nil {
		return nil, "", err
	}

	var resp retrieveUserQuotaResponse
	if err := json.Unmarshal(respBody, &resp); err != nil {
		return nil, "", fmt.Errorf("parse retrieveUserQuota response: %w", err)
	}

	return &resp, "retrieveUserQuota", nil
}

func codeAssistPostWithEndpoint(ctx context.Context, accessToken, method string, body interface{}, baseURL string, client *http.Client) ([]byte, error) {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	apiURL := fmt.Sprintf("%s/%s:%s", baseURL, codeAssistAPIVersion, method)

	jsonBody, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", apiURL, bytes.NewReader(jsonBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+accessToken)

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s HTTP %d: %s", method, resp.StatusCode, shared.Truncate(string(respBody), 200))
	}

	return respBody, nil
}

func formatWindow(d time.Duration) string {
	if d <= 0 {
		return "expired"
	}
	hours := int(d.Hours())
	minutes := int(d.Minutes()) % 60

	if hours >= 24 {
		days := hours / 24
		if days == 1 {
			return "~1 day"
		}
		return fmt.Sprintf("~%dd", days)
	}
	if hours > 0 && minutes > 0 {
		return fmt.Sprintf("%dh%dm", hours, minutes)
	}
	if hours > 0 {
		return fmt.Sprintf("%dh", hours)
	}
	return fmt.Sprintf("%dm", minutes)
}

type quotaAggregationResult struct {
	bucketCount   int
	modelCount    int
	worstFraction float64
}

type quotaAggregate struct {
	modelID           string
	tokenType         string
	remainingFraction float64
	resetAt           time.Time
	hasReset          bool
}

func applyLoadCodeAssistMetadata(snap *core.UsageSnapshot, resp *loadCodeAssistResponse) {
	if resp == nil {
		return
	}

	snap.Raw["gcp_managed"] = fmt.Sprintf("%t", resp.GCPManaged)
	if resp.UpgradeSubscriptionURI != "" {
		snap.Raw["upgrade_uri"] = resp.UpgradeSubscriptionURI
	}
	if resp.UpgradeSubscriptionType != "" {
		snap.Raw["upgrade_type"] = resp.UpgradeSubscriptionType
	}

	if resp.CurrentTier != nil {
		if resp.CurrentTier.ID != "" {
			snap.Raw["tier_id"] = resp.CurrentTier.ID
		}
		if resp.CurrentTier.Name != "" {
			snap.Raw["tier_name"] = resp.CurrentTier.Name
		}
		if resp.CurrentTier.Description != "" {
			snap.Raw["tier_description"] = shared.Truncate(strings.TrimSpace(resp.CurrentTier.Description), 200)
		}
		snap.Raw["tier_uses_gcp_tos"] = fmt.Sprintf("%t", resp.CurrentTier.UsesGCPTOS)
		snap.Raw["tier_user_project"] = fmt.Sprintf("%t", resp.CurrentTier.UserDefinedCloudAICompanionProject)
	}

	allowedTiers := float64(len(resp.AllowedTiers))
	ineligibleTiers := float64(len(resp.IneligibleTiers))
	snap.Metrics["allowed_tiers"] = core.Metric{Used: &allowedTiers, Unit: "tiers", Window: "current"}
	snap.Metrics["ineligible_tiers"] = core.Metric{Used: &ineligibleTiers, Unit: "tiers", Window: "current"}

	if len(resp.AllowedTiers) > 0 {
		names := make([]string, 0, len(resp.AllowedTiers))
		for _, tier := range resp.AllowedTiers {
			if tier.Name != "" {
				names = append(names, tier.Name)
			} else if tier.ID != "" {
				names = append(names, tier.ID)
			}
		}
		if len(names) > 0 {
			snap.Raw["allowed_tier_names"] = strings.Join(names, ", ")
		}
	}

	if len(resp.IneligibleTiers) > 0 {
		reasons := make([]string, 0, len(resp.IneligibleTiers))
		for _, tier := range resp.IneligibleTiers {
			if tier.ReasonMessage != "" {
				reasons = append(reasons, tier.ReasonMessage)
			} else if tier.ReasonCode != "" {
				reasons = append(reasons, tier.ReasonCode)
			}
		}
		if len(reasons) > 0 {
			snap.Raw["ineligible_reasons"] = strings.Join(reasons, " | ")
		}
	}
}

func applyQuotaBuckets(snap *core.UsageSnapshot, buckets []bucketInfo) quotaAggregationResult {
	result := quotaAggregationResult{bucketCount: len(buckets), worstFraction: 1.0}
	if len(buckets) == 0 {
		return result
	}

	aggregates := make(map[string]quotaAggregate)
	expiredCount := 0
	now := time.Now()
	for _, bucket := range buckets {
		fraction, ok := bucketRemainingFraction(bucket)
		if !ok {
			continue
		}
		if fraction < 0 {
			fraction = 0
		}
		if fraction > 1 {
			fraction = 1
		}

		modelID := normalizeQuotaModelID(bucket.ModelID)
		tokenType := strings.ToLower(strings.TrimSpace(bucket.TokenType))
		if tokenType == "" {
			tokenType = "requests"
		}

		var resetAt time.Time
		hasReset := false
		if bucket.ResetTime != "" {
			if parsed, err := time.Parse(time.RFC3339, bucket.ResetTime); err == nil {
				resetAt = parsed
				hasReset = true
				if !resetAt.After(now) {
					expiredCount++
					continue
				}
			}
		}

		key := modelID + "|" + tokenType
		current, exists := aggregates[key]
		if !exists || fraction < current.remainingFraction {
			aggregates[key] = quotaAggregate{
				modelID:           modelID,
				tokenType:         tokenType,
				remainingFraction: fraction,
				resetAt:           resetAt,
				hasReset:          hasReset,
			}
			continue
		}
		if exists && fraction == current.remainingFraction && hasReset && (!current.hasReset || resetAt.Before(current.resetAt)) {
			current.resetAt = resetAt
			current.hasReset = true
			aggregates[key] = current
		}
	}

	if len(aggregates) == 0 {
		if expiredCount > 0 {
			snap.Raw["quota_expired_buckets_ignored"] = fmt.Sprintf("%d", expiredCount)
		}
		return result
	}

	keys := slices.Sorted(maps.Keys(aggregates))

	modelWorst := make(map[string]float64)
	var summary []string

	worstFraction := 1.0
	var worstMetric core.Metric
	worstFound := false
	var worstReset time.Time
	worstHasReset := false

	proFraction := 1.0
	var proMetric core.Metric
	proFound := false
	var proReset time.Time
	proHasReset := false

	flashFraction := 1.0
	var flashMetric core.Metric
	flashFound := false
	var flashReset time.Time
	flashHasReset := false

	for _, key := range keys {
		agg := aggregates[key]
		window := "daily"
		if agg.hasReset {
			window = formatWindow(time.Until(agg.resetAt))
		}
		metric := quotaMetricFromFraction(agg.remainingFraction, window)

		metricKey := "quota_model_" + cmp.Or(shared.SanitizeMetricName(agg.modelID), "unknown") + "_" + cmp.Or(shared.SanitizeMetricName(agg.tokenType), "unknown")
		snap.Metrics[metricKey] = metric
		if agg.hasReset {
			snap.Resets[metricKey+"_reset"] = agg.resetAt
		}

		usedPct := 100 - agg.remainingFraction*100
		summary = append(summary, fmt.Sprintf("%s %.1f%% used", agg.modelID, usedPct))

		if prev, ok := modelWorst[agg.modelID]; !ok || agg.remainingFraction < prev {
			modelWorst[agg.modelID] = agg.remainingFraction
		}

		if !worstFound || agg.remainingFraction < worstFraction {
			worstFraction = agg.remainingFraction
			worstMetric = metric
			worstFound = true
			worstReset = agg.resetAt
			worstHasReset = agg.hasReset
		}

		modelLower := strings.ToLower(agg.modelID)
		if strings.Contains(modelLower, "pro") && (!proFound || agg.remainingFraction < proFraction) {
			proFraction = agg.remainingFraction
			proMetric = metric
			proFound = true
			proReset = agg.resetAt
			proHasReset = agg.hasReset
		}
		if strings.Contains(modelLower, "flash") && (!flashFound || agg.remainingFraction < flashFraction) {
			flashFraction = agg.remainingFraction
			flashMetric = metric
			flashFound = true
			flashReset = agg.resetAt
			flashHasReset = agg.hasReset
		}
	}

	if len(summary) > maxBreakdownRaw {
		summary = summary[:maxBreakdownRaw]
	}
	if len(summary) > 0 {
		snap.Raw["quota_models"] = strings.Join(summary, ", ")
	}

	if worstFound {
		snap.Metrics["quota"] = worstMetric
		if worstHasReset {
			snap.Resets["quota_reset"] = worstReset
		}
		result.worstFraction = worstFraction
	}
	if proFound {
		snap.Metrics["quota_pro"] = proMetric
		if proHasReset {
			snap.Resets["quota_pro_reset"] = proReset
		}
	}
	if flashFound {
		snap.Metrics["quota_flash"] = flashMetric
		if flashHasReset {
			snap.Resets["quota_flash_reset"] = flashReset
		}
	}

	lowCount := 0
	exhaustedCount := 0
	for _, fraction := range modelWorst {
		if fraction <= 0 {
			exhaustedCount++
		}
		if fraction < quotaNearLimitFraction {
			lowCount++
		}
	}
	modelCount := len(modelWorst)
	result.modelCount = modelCount
	snap.Raw["quota_models_tracked"] = fmt.Sprintf("%d", modelCount)
	if expiredCount > 0 {
		snap.Raw["quota_expired_buckets_ignored"] = fmt.Sprintf("%d", expiredCount)
	}

	modelCountF := float64(modelCount)
	lowCountF := float64(lowCount)
	exhaustedCountF := float64(exhaustedCount)
	snap.Metrics["quota_models_tracked"] = core.Metric{Used: &modelCountF, Unit: "models", Window: "daily"}
	snap.Metrics["quota_models_low"] = core.Metric{Used: &lowCountF, Unit: "models", Window: "daily"}
	snap.Metrics["quota_models_exhausted"] = core.Metric{Used: &exhaustedCountF, Unit: "models", Window: "daily"}

	return result
}

func quotaMetricFromFraction(remainingFraction float64, window string) core.Metric {
	limit := 100.0
	remaining := remainingFraction * 100
	used := 100 - remaining
	return core.Metric{
		Limit:     &limit,
		Remaining: &remaining,
		Used:      &used,
		Unit:      "%",
		Window:    window,
	}
}

func normalizeQuotaModelID(modelID string) string {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return "all_models"
	}
	modelID = strings.TrimPrefix(modelID, "models/")
	modelID = strings.TrimSuffix(modelID, "_vertex")
	return modelID
}

func bucketRemainingFraction(bucket bucketInfo) (float64, bool) {
	if bucket.RemainingFraction != nil {
		return *bucket.RemainingFraction, true
	}
	if bucket.RemainingAmount == "" {
		return 0, false
	}
	return parseRemainingAmountFraction(bucket.RemainingAmount)
}

func parseRemainingAmountFraction(raw string) (float64, bool) {
	s := strings.TrimSpace(strings.ToLower(raw))
	if s == "" {
		return 0, false
	}

	if strings.HasSuffix(s, "%") {
		value, err := strconv.ParseFloat(strings.TrimSuffix(s, "%"), 64)
		if err != nil {
			return 0, false
		}
		return value / 100, true
	}

	if strings.Contains(s, "/") {
		parts := strings.SplitN(s, "/", 2)
		if len(parts) != 2 {
			return 0, false
		}
		numerator, err1 := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
		denominator, err2 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		if err1 != nil || err2 != nil || denominator <= 0 {
			return 0, false
		}
		return numerator / denominator, true
	}

	value, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	if value > 1 {
		return value / 100, true
	}
	return value, true
}

func applyQuotaStatus(snap *core.UsageSnapshot, worstFraction float64) {
	if worstFraction < 0 {
		return
	}

	desired := core.StatusOK
	if worstFraction <= 0 {
		desired = core.StatusLimited
	} else if worstFraction < quotaNearLimitFraction {
		desired = core.StatusNearLimit
	}

	if snap.Status == core.StatusAuth || snap.Status == core.StatusError {
		return
	}

	severity := map[core.Status]int{
		core.StatusOK:        0,
		core.StatusNearLimit: 1,
		core.StatusLimited:   2,
	}
	if severity[desired] > severity[snap.Status] {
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
		// npm, nvm and Homebrew link the executable to
		// <prefix>/node_modules/@google/gemini-cli/bundle/gemini.js.
		if real, err := filepath.EvalSymlinks(bin); err == nil {
			for d := filepath.Dir(real); d != filepath.Dir(d); d = filepath.Dir(d) {
				if filepath.Base(d) == "gemini-cli" && filepath.Base(filepath.Dir(d)) == "@google" {
					add(d)
					break
				}
			}
		}
		// Windows npm puts gemini.cmd beside node_modules.
		add(filepath.Join(filepath.Dir(bin), "node_modules", "@google", "gemini-cli"))
	}

	roots := []string{"/usr/local/lib/node_modules", "/usr/lib/node_modules", "/opt/homebrew/lib/node_modules"}
	if home, err := os.UserHomeDir(); err == nil {
		roots = append(roots,
			filepath.Join(home, ".npm-global", "lib", "node_modules"),
			filepath.Join(home, ".local", "lib", "node_modules"),
		)
	}
	if appData := os.Getenv("APPDATA"); appData != "" {
		roots = append(roots, filepath.Join(appData, "npm", "node_modules"))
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
