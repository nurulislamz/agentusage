package providers

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

var antigravity = core.Provider{
	ID: "antigravity", Name: "Antigravity CLI",
	Quotas: [][2]string{
		{"quota_gemini_5h", "Gemini"},
		{"quota_gemini_weekly", "Gemini"},
		{"quota_claude_5h", "Claude/Opus"},
		{"quota_claude_weekly", "Claude/Opus"},
	},
	Fetch: fetchAntigravity,
}

const (
	antigravityURL = "https://daily-cloudcode-pa.googleapis.com/v1internal"
	// Google leaves quota groups out of its answers to clients it considers too
	// old, so identify as a current agy release.
	antigravityUserAgent = "antigravity/cli/1.6.4"
)

// Variable so tests can point it at their own server.
var googleTokenURL = "https://oauth2.googleapis.com/token"

func fetchAntigravity(ctx context.Context, acct core.AccountConfig, last core.UsageSnapshot) (core.UsageSnapshot, error) {
	snap := core.NewUsageSnapshot(acct.Provider, acct.ID)
	snap.SetAttribute(oauthClientAttr, last.Attributes[oauthClientAttr])

	var summary struct {
		Groups []struct {
			Buckets []struct {
				BucketID, ResetTime string
				RemainingFraction   *float64
				Disabled            bool
			}
		}
	}
	var models struct {
		Models map[string]struct {
			QuotaInfo struct {
				RemainingFraction *float64
				ResetTime         string
			}
		}
	}
	token, err := antigravityToken(ctx, acct, &snap, false)
	call := func(method string, out any) error {
		headers := map[string]string{
			"User-Agent": antigravityUserAgent,
			// Without this, a unified sign-in is told every model is at 100%.
			"X-Aicode-Account-Track": "consumer",
		}
		err := request(ctx, strings.TrimRight(cmp.Or(acct.BaseURL, antigravityURL), "/")+":"+method, token, headers, struct{}{}, out)
		if err != nil {
			return fmt.Errorf("%s: %w", method, err)
		}
		return nil
	}
	if err == nil {
		if err = call("retrieveUserQuotaSummary", &summary); httpStatus(err) == http.StatusUnauthorized {
			// The stored expiry can lie: renew the token and try once more.
			if token, err = antigravityToken(ctx, acct, &snap, true); err == nil {
				err = call("retrieveUserQuotaSummary", &summary)
			}
		}
	}
	const rejected = "Antigravity quota API rejected credentials"
	forbidden := httpStatus(err) == http.StatusForbidden
	switch signIn := signInError(""); {
	case err == nil, forbidden:
	case errors.As(err, &signIn):
		snap.Status, snap.Message = core.StatusAuth, "Antigravity OAuth token unavailable"
		return snap, err
	case httpStatus(err) == http.StatusUnauthorized:
		snap.Status, snap.Message = core.StatusAuth, rejected
		return snap, err
	case httpStatus(err) == http.StatusTooManyRequests:
		snap.Status, snap.Message = core.StatusLimited, "Antigravity quota API rate limited"
		return snap, err
	default:
		return snap, err
	}

	// left is the unused share (0-1) of one quota window.
	type bucket struct {
		left  float64
		reset time.Time
	}
	now, buckets := time.Now(), map[string]bucket{}
	modelsErr := call("fetchAvailableModels", &models)
	if modelsErr != nil {
		snap.Diagnostics["models_api_error"] = modelsErr.Error()
	}
	for id, m := range models.Models {
		reset, err := time.Parse(time.RFC3339, m.QuotaInfo.ResetTime)
		left := m.QuotaInfo.RemainingFraction
		if err != nil || left == nil || !strings.HasPrefix(strings.ToLower(id), "gemini") {
			continue
		}
		// Only the limit that binds a model is reported, and how far away its
		// reset is tells which one that is.
		name := "gemini-5h"
		if until := reset.Sub(now); until > 24*time.Hour {
			name = "gemini-weekly"
		} else if until > 6*time.Hour {
			continue
		}
		if b, ok := buckets[name]; !ok || *left < b.left {
			buckets[name] = bucket{*left, reset}
		}
	}
	// The summary wins, but is forbidden to accounts without the Claude/GPT
	// group, who still have Gemini quotas.
	for _, group := range summary.Groups {
		for _, b := range group.Buckets {
			// A used-up weekly limit disables the 5h one, which still reports 100%.
			if b.BucketID != "" && b.RemainingFraction != nil && !b.Disabled {
				reset, _ := time.Parse(time.RFC3339, b.ResetTime)
				buckets[b.BucketID] = bucket{*b.RemainingFraction, reset}
			}
		}
	}
	if len(buckets) == 0 {
		// A 403 on the summary alone is normal for Gemini-only accounts. Only
		// treat credentials as dead when the models call also rejects them —
		// otherwise a models outage would clear last-good quotas via AUTH.
		if modelsErr != nil {
			switch httpStatus(modelsErr) {
			case http.StatusUnauthorized, http.StatusForbidden:
				snap.Status, snap.Message = core.StatusAuth, rejected
			}
			return snap, modelsErr
		}
		if forbidden {
			snap.Status, snap.Message = core.StatusAuth, rejected
			return snap, err
		}
		return snap, errors.New("quota API returned no buckets")
	}

	// Gemini and Claude/GPT models draw on separate pools, and while both exist
	// the healthier one can still be used.
	const none = 2.0
	gemini, other, all, allReset := none, none, none, time.Time{}
	for _, name := range slices.Sorted(maps.Keys(buckets)) {
		b := buckets[name]
		if !b.reset.IsZero() && !b.reset.After(now) {
			b = bucket{left: 1}
		}
		name = strings.Trim(nonAlphanumeric.ReplaceAllString(strings.ToLower(name), "_"), "_")
		window := "quota"
		if strings.Contains(name, "5h") {
			window = "5h"
		} else if strings.Contains(name, "weekly") || strings.Contains(name, "7d") {
			window = "7d"
		}
		snap.SetQuota("quota_"+name, window, b.left*100, b.reset)
		if period, ok := strings.CutPrefix(name, "3p_"); ok {
			snap.SetQuota("quota_claude_"+period, window, b.left*100, b.reset)
		}
		if strings.Contains(name, "gemini") {
			gemini = min(gemini, b.left)
		} else {
			other = min(other, b.left)
		}
		if b.left < all {
			all, allReset = b.left, b.reset
		}
	}
	// A weekly report alone means the 5h window is untouched, unless the
	// weekly quota is gone.
	for _, pool := range []string{"gemini", "claude", "3p"} {
		weekly, hasWeekly := snap.Metrics["quota_"+pool+"_weekly"]
		if _, has5h := snap.Metrics["quota_"+pool+"_5h"]; hasWeekly && !has5h {
			left := 100.0
			if weekly.Left() <= 0 {
				left = 0
			}
			snap.SetQuota("quota_"+pool+"_5h", "5h", left, time.Time{})
		}
	}
	// While the 5h limit binds, the weekly reset goes unreported.
	const weekly = "quota_gemini_weekly"
	if _, ok := snap.Metrics[weekly]; ok && snap.Resets[weekly].IsZero() && last.Resets[weekly].After(now) {
		snap.Resets[weekly] = last.Resets[weekly]
	}

	overall := all
	if gemini != none && other != none {
		overall = max(gemini, other)
	}
	snap.SetQuota("quota", "quota", overall*100, allReset)
	snap.Message = "Antigravity quota"
	switch {
	case overall <= 0:
		snap.Status = core.StatusLimited
	case overall < 0.15:
		snap.Status = core.StatusNearLimit
	default:
		snap.Status = core.StatusOK
	}
	return snap, nil
}

var nonAlphanumeric = regexp.MustCompile(`[^a-z0-9]+`)

// googleToken is the sign-in agy keeps in its settings folder.
type googleToken struct {
	AccessToken  string `json:"access_token,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
	TokenType    string `json:"token_type,omitempty"`
	Expiry       string `json:"expiry,omitempty"`
}

func (t googleToken) expired() bool {
	expiry, err := time.Parse(time.RFC3339, strings.TrimSpace(t.Expiry))
	return t.AccessToken == "" || err == nil && time.Until(expiry) <= time.Minute
}

// antigravityTokenFile is the sign-in agy uses. Since 1.6 it writes the unified
// one and prefers it when both exist.
func antigravityTokenFile(acct core.AccountConfig) string {
	file := filepath.Join(acct.ConfigDir, "antigravity-oauth-token")
	if core.FileExists(file + "-unified") {
		file += "-unified"
	}
	return cmp.Or(acct.AuthFile, file)
}

func readGoogleToken(path string) (googleToken, error) {
	var file struct {
		googleToken              // older files have no "token" object
		Token       *googleToken `json:"token"`
	}
	if err := readJSON(path, &file); err != nil {
		return googleToken{}, err
	}
	return *cmp.Or(file.Token, &file.googleToken), nil
}

// saveGoogleToken updates the token file, keeping the fields agentusage
// doesn't know.
func saveGoogleToken(path string, token googleToken) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var file map[string]json.RawMessage
	if err := json.Unmarshal(data, &file); err != nil {
		return err
	}
	patch, _ := json.Marshal(token)
	for key, old := range file {
		if strings.EqualFold(key, "token") {
			inner, err := mergeJSON(old, patch)
			if err != nil {
				return err
			}
			patch, _ = json.Marshal(map[string]json.RawMessage{key: inner})
		}
	}
	if data, err = mergeJSON(data, patch); err != nil {
		return err
	}
	return core.WriteFileAtomic(path, append(data, '\n'))
}

// mergeJSON sets the fields of patch in the object base.
func mergeJSON(base, patch []byte) ([]byte, error) {
	var out map[string]json.RawMessage
	if err := errors.Join(json.Unmarshal(base, &out), json.Unmarshal(patch, &out)); err != nil {
		return nil, err
	}
	return json.MarshalIndent(out, "", "  ")
}

// antigravityToken returns a usable access token, renewing it when it has
// expired or, with force, was refused by the API.
func antigravityToken(ctx context.Context, acct core.AccountConfig, snap *core.UsageSnapshot, force bool) (string, error) {
	path := antigravityTokenFile(acct)
	old, err := readGoogleToken(path)
	if err != nil {
		return "", signInError(fmt.Sprintf("reading %s: %v", path, err))
	}
	usable := func(t googleToken) bool { return !t.expired() && (!force || t.AccessToken != old.AccessToken) }
	if usable(old) {
		return old.AccessToken, nil
	}
	lock, err := core.Lock(ctx, path+".lock")
	if err != nil {
		return "", err
	}
	defer lock.Close()
	current, err := readGoogleToken(path)
	if err == nil && usable(current) { // renewed by another process meanwhile
		return current.AccessToken, nil
	}
	if current.RefreshToken == "" {
		return "", signInError("token expired and no refresh token available")
	}
	// Not cut short with the poll ctx: Google may rotate the refresh token as
	// soon as it answers, so the new tokens have to be saved even if the
	// engine's 8s budget already ended (same pattern as Claude/Codex renewals).
	renewCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	renewed, err := renewGoogleToken(renewCtx, current.RefreshToken, snap)
	if err != nil {
		return "", err
	}
	// agy doesn't take the lock; keep a sign-in it made while we renewed.
	if now, err := readGoogleToken(path); err == nil && now.AccessToken != current.AccessToken && !now.expired() {
		return now.AccessToken, nil
	}
	return renewed.AccessToken, saveGoogleToken(path, renewed)
}

type oauthClient struct{ id, secret string }

// oauthClientAttr remembers which OAuth client an account's sign-in belongs
// to, as an index into oauthClients: agy's old and unified sign-ins differ.
const oauthClientAttr = "oauth_client"

func renewGoogleToken(ctx context.Context, refreshToken string, snap *core.UsageSnapshot) (googleToken, error) {
	clients := oauthClients()
	known, _ := strconv.Atoi(snap.Attributes[oauthClientAttr])
	var err error = signInError("no OAuth client found: agy isn't installed, and ANTIGRAVITY_CLIENT_ID and ANTIGRAVITY_CLIENT_SECRET aren't set")
	for i := range clients {
		i = (max(known, 0) + i) % len(clients)
		var reply struct {
			googleToken
			ExpiresIn int64 `json:"expires_in"`
		}
		err = request(ctx, googleTokenURL, "", nil, url.Values{
			"client_id":     {clients[i].id},
			"client_secret": {clients[i].secret},
			"refresh_token": {refreshToken},
			"grant_type":    {"refresh_token"},
		}, &reply)
		if he := (*httpError)(nil); errors.As(err, &he) && (he.status == http.StatusBadRequest || he.status == http.StatusUnauthorized) {
			var refusal struct{ Error string }
			_ = json.Unmarshal([]byte(he.body), &refusal)
			err = signInError(cmp.Or(refusal.Error, "invalid_grant"))
			if refusal.Error == "invalid_client" || refusal.Error == "unauthorized_client" {
				continue // it belongs to another client
			}
		} else if err == nil && reply.AccessToken == "" {
			err = errors.New("no access token in the answer")
		}
		if err != nil {
			break
		}
		token := reply.googleToken
		// Always set Expiry so mergeJSON replaces a stale past date. Without
		// expires_in, assume one hour — omitempty would otherwise leave the
		// old expiry and force a refresh on every poll.
		life := time.Hour
		if reply.ExpiresIn > 0 {
			life = time.Duration(reply.ExpiresIn) * time.Second
		}
		token.Expiry = time.Now().UTC().Add(life).Format(time.RFC3339Nano)
		snap.Attributes[oauthClientAttr] = strconv.Itoa(i)
		return token, nil
	}
	return googleToken{}, fmt.Errorf("token renewal: %w", err)
}

const clientIDSuffix = ".apps.googleusercontent.com"

var (
	clientIDRe = regexp.MustCompile(`\D\d{10,14}-[a-z0-9]+$`)
	// Nothing separates a secret from the text after it, so match its exact length.
	clientSecretRe = regexp.MustCompile(`GOCSPX-[A-Za-z0-9_-]{28}`)
)

// oauthClients returns the OAuth client from the environment, or every ID and
// secret pairing in the agy binary. That is hundreds of MB, so it is searched
// in blocks, which overlap by more than the longest match.
func oauthClients() (clients []oauthClient) {
	id, secret := os.Getenv("ANTIGRAVITY_CLIENT_ID"), os.Getenv("ANTIGRAVITY_CLIENT_SECRET")
	if id != "" && secret != "" {
		return []oauthClient{{id, secret}}
	}
	file, err := os.Open(FindBinary("agy"))
	if err != nil {
		return nil
	}
	defer file.Close()
	ids, secrets := map[string]bool{}, map[string]bool{}
	block := make([]byte, 1<<20)
	for offset := int64(0); err == nil; offset += int64(len(block)) - 128 {
		var n int
		n, err = file.ReadAt(block, offset)
		for rest := block[:n]; ; {
			before, after, found := bytes.Cut(rest, []byte(clientIDSuffix))
			if !found {
				break
			}
			if id := clientIDRe.Find(before[max(0, len(before)-64):]); id != nil {
				ids[string(id[1:])+clientIDSuffix] = true
			}
			rest = after
		}
		for _, secret := range clientSecretRe.FindAll(block[:n], -1) {
			secrets[string(secret)] = true
		}
	}
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		for _, secret := range slices.Sorted(maps.Keys(secrets)) {
			clients = append(clients, oauthClient{id, secret})
		}
	}
	return clients
}

// AccountStatus says for `agentusage list` how far an account is set up.
func AccountStatus(acct core.AccountConfig) string {
	if acct.Provider == "antigravity" {
		tokenFile, profile := antigravityTokenFile(acct), filepath.Dir(acct.ConfigDir)
		if token, err := readGoogleToken(tokenFile); err == nil && token.AccessToken != "" {
			return "Ready"
		}
		if acct.Box != "" {
			for _, file := range []string{tokenFile, filepath.Join(profile, "oauth_creds.json"), filepath.Join(profile, "gemini-credentials.json")} {
				if core.FileExists(file) {
					return "Authenticated"
				}
			}
			return "Initialized"
		}
	}
	if acct.AuthFile != "" || acct.Binary != "" {
		return "Ready"
	}
	return "Configured"
}
