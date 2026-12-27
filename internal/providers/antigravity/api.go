package antigravity

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

const (
	defaultQuotaEndpoint = "https://daily-cloudcode-pa.googleapis.com/v1internal"
	// Google leaves quota groups out of its answers to clients it considers too
	// old, so identify as a current agy release.
	quotaUserAgent = "antigravity/cli/1.6.4"
)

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
	Disabled          bool     `json:"disabled,omitempty"`
}

// call POSTs to one Cloud Code method. Errors name the method and, for a
// non-200 response, wrap *shared.HTTPError.
func call(ctx context.Context, method, accessToken, baseURL string, client *http.Client, out any) error {
	_, err := shared.Request(ctx, client, http.MethodPost, strings.TrimRight(baseURL, "/")+":"+method,
		accessToken, map[string]string{
			"User-Agent": quotaUserAgent,
			// Without this, a unified sign-in is told every model is at 100%.
			"X-Aicode-Account-Track": "consumer",
		}, struct{}{}, out)
	if err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	return nil
}

func retrieveUserQuotaSummary(ctx context.Context, accessToken, baseURL string, client *http.Client) (out quotaSummaryResponse, err error) {
	err = call(ctx, "retrieveUserQuotaSummary", accessToken, baseURL, client, &out)
	return out, err
}

func quotaMapFromSummary(summary quotaSummaryResponse) map[string]shared.Quota {
	out := make(map[string]shared.Quota)
	for _, group := range summary.Groups {
		for _, bucket := range group.Buckets {
			id := strings.TrimSpace(bucket.BucketID)
			// A used-up weekly limit disables the 5h one, which still reports 100%.
			if id == "" || bucket.Disabled {
				continue
			}
			out[id] = shared.Quota{
				RemainingFraction: bucket.RemainingFraction,
				ResetTime:         strings.TrimSpace(bucket.ResetTime),
			}
		}
	}
	return out
}

// availableModelsResponse is the part of fetchAvailableModels we read: each
// model's remaining quota and next reset. It fills in Gemini quotas for accounts
// whose summary is forbidden or lacks them.
type availableModelsResponse struct {
	Models map[string]availableModel `json:"models"`
}

type availableModel struct {
	QuotaInfo *struct {
		RemainingFraction *float64 `json:"remainingFraction"`
		ResetTime         string   `json:"resetTime,omitempty"`
	} `json:"quotaInfo,omitempty"`
}

func fetchAvailableModels(ctx context.Context, accessToken, baseURL string, client *http.Client) (out availableModelsResponse, err error) {
	err = call(ctx, "fetchAvailableModels", accessToken, baseURL, client, &out)
	return out, err
}

// geminiBuckets folds per-model Gemini quotas into gemini-5h and
// gemini-weekly buckets. A model's reset horizon tells which limit binds it
// (about 5 hours away for the 5h window, days away for the weekly one); each
// bucket takes the lowest remaining fraction among its models.
func geminiBuckets(resp availableModelsResponse, now time.Time) map[string]shared.Quota {
	out := map[string]shared.Quota{}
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
		out[bucket] = shared.Quota{RemainingFraction: &frac, ResetTime: reset.UTC().Format(time.RFC3339)}
	}
	return out
}

type quotaPayload struct {
	Model      quotaModel              `json:"model"`
	Quota      map[string]shared.Quota `json:"quota"`
	PlanTier   string                  `json:"plan_tier"`
	ReceivedAt time.Time               `json:"received_at"`
}

type quotaModel struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
}
