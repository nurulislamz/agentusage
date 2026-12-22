package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	defaultQuotaEndpoint = "https://daily-cloudcode-pa.googleapis.com/v1internal"
	quotaUserAgent       = "antigravity"
)

// APIError represents a typed HTTP error returned by the Antigravity quota API.
type APIError struct {
	StatusCode int
	Message    string
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("retrieveUserQuotaSummary HTTP %d: %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("retrieveUserQuotaSummary HTTP %d", e.StatusCode)
}

// IsUnauthorized reports whether the error is HTTP 401 Unauthorized.
func (e *APIError) IsUnauthorized() bool {
	return e != nil && e.StatusCode == http.StatusUnauthorized
}

// IsForbidden reports whether the error is HTTP 403 Forbidden.
func (e *APIError) IsForbidden() bool {
	return e != nil && e.StatusCode == http.StatusForbidden
}

// IsRateLimited reports whether the error is HTTP 429 Too Many Requests.
func (e *APIError) IsRateLimited() bool {
	return e != nil && e.StatusCode == http.StatusTooManyRequests
}

type quotaSummaryResponse struct {
	Groups []quotaGroup `json:"groups"`
}

type quotaGroup struct {
	Buckets []quotaBucket `json:"buckets"`
}

type quotaBucket struct {
	BucketID          string   `json:"bucketId"`
	ResetTime         string   `json:"resetTime,omitempty"`
	RemainingFraction *float64 `json:"remainingFraction"`
}

func retrieveUserQuotaSummary(ctx context.Context, accessToken, baseURL string, client *http.Client) (quotaSummaryResponse, error) {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	if strings.TrimSpace(baseURL) == "" {
		baseURL = defaultQuotaEndpoint
	}
	apiURL := strings.TrimRight(baseURL, "/") + ":retrieveUserQuotaSummary"

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader([]byte("{}")))
	if err != nil {
		return quotaSummaryResponse{}, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", quotaUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return quotaSummaryResponse{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		var retryAfter time.Duration
		if raStr := resp.Header.Get("Retry-After"); raStr != "" {
			if secs, err := strconv.Atoi(raStr); err == nil && secs > 0 {
				retryAfter = time.Duration(secs) * time.Second
			}
		}
		return quotaSummaryResponse{}, &APIError{
			StatusCode: resp.StatusCode,
			Message:    http.StatusText(resp.StatusCode),
			RetryAfter: retryAfter,
		}
	}

	var decoded quotaSummaryResponse
	if err := json.Unmarshal(body, &decoded); err != nil {
		return quotaSummaryResponse{}, fmt.Errorf("parse retrieveUserQuotaSummary: %w", err)
	}
	return decoded, nil
}

func quotaMapFromSummary(summary quotaSummaryResponse) map[string]quotaBucketState {
	out := make(map[string]quotaBucketState)
	for _, group := range summary.Groups {
		for _, bucket := range group.Buckets {
			id := strings.TrimSpace(bucket.BucketID)
			if id == "" {
				continue
			}
			out[id] = quotaBucketState{
				RemainingFraction: bucket.RemainingFraction,
				ResetTime:         strings.TrimSpace(bucket.ResetTime),
			}
		}
	}
	return out
}

// availableModelsResponse is the part of fetchAvailableModels we read: each
// model's remaining quota and next reset. Gemini quotas only appear here;
// retrieveUserQuotaSummary reports the Claude/GPT group alone.
type availableModelsResponse struct {
	Models map[string]availableModel `json:"models"`
}

type availableModel struct {
	QuotaInfo *struct {
		RemainingFraction *float64 `json:"remainingFraction"`
		ResetTime         string   `json:"resetTime,omitempty"`
	} `json:"quotaInfo,omitempty"`
}

func fetchAvailableModels(ctx context.Context, accessToken, baseURL string, client *http.Client) (availableModelsResponse, error) {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	if strings.TrimSpace(baseURL) == "" {
		baseURL = defaultQuotaEndpoint
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+":fetchAvailableModels", bytes.NewReader([]byte("{}")))
	if err != nil {
		return availableModelsResponse{}, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", quotaUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return availableModelsResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return availableModelsResponse{}, &APIError{StatusCode: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
	}
	var decoded availableModelsResponse
	if err := json.NewDecoder(resp.Body).Decode(&decoded); err != nil {
		return availableModelsResponse{}, fmt.Errorf("parse fetchAvailableModels: %w", err)
	}
	return decoded, nil
}

// geminiBuckets folds per-model Gemini quotas into gemini-5h and
// gemini-weekly buckets. A model's reset horizon tells which limit binds it
// (about 5 hours away for the 5h window, days away for the weekly one); each
// bucket takes the lowest remaining fraction among its models.
func geminiBuckets(resp availableModelsResponse, now time.Time) map[string]quotaBucketState {
	out := map[string]quotaBucketState{}
	for id, m := range resp.Models {
		if !strings.HasPrefix(strings.ToLower(id), "gemini") || m.QuotaInfo == nil || m.QuotaInfo.RemainingFraction == nil {
			continue
		}
		reset, err := time.Parse(time.RFC3339, strings.TrimSpace(m.QuotaInfo.ResetTime))
		if err != nil {
			continue
		}
		var bucket string
		switch until := reset.Sub(now); {
		case until <= 6*time.Hour:
			bucket = "gemini-5h"
		case until > 24*time.Hour:
			bucket = "gemini-weekly"
		default:
			continue
		}
		frac := *m.QuotaInfo.RemainingFraction
		if cur, ok := out[bucket]; ok && *cur.RemainingFraction <= frac {
			continue
		}
		out[bucket] = quotaBucketState{RemainingFraction: &frac, ResetTime: reset.UTC().Format(time.RFC3339)}
	}
	return out
}

// Internal projection types shared by the API parser and quota metrics.
type quotaPayload struct {
	Model      quotaModel                  `json:"model"`
	Quota      map[string]quotaBucketState `json:"quota"`
	Product    string                      `json:"product"`
	PlanTier   string                      `json:"plan_tier"`
	Email      string                      `json:"email"`
	ReceivedAt time.Time                   `json:"received_at"`
}

type quotaModel struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
}

type quotaBucketState struct {
	RemainingFraction *float64 `json:"remaining_fraction"`
	ResetTime         string   `json:"reset_time"`
	ResetInSeconds    *int64   `json:"reset_in_seconds"`
	Disabled          bool     `json:"disabled"`
}
