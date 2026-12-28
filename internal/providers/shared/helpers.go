package shared

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	neturl "net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

const maxResponseBytes = 8 << 20

var defaultHTTPClient = &http.Client{Timeout: 30 * time.Second}

// HTTPError is a non-200 response.
type HTTPError struct {
	StatusCode int
	Header     http.Header
	Body       string
}

func (e *HTTPError) Error() string { return fmt.Sprintf("HTTP %d", e.StatusCode) }

// Unauthorized reports a 401 or 403.
func (e *HTTPError) Unauthorized() bool {
	return e.StatusCode == http.StatusUnauthorized || e.StatusCode == http.StatusForbidden
}

// Request sends one HTTP request and decodes a 200 JSON response into out
// (skipped when out is nil; a *[]byte receives the raw body). url.Values bodies
// are sent as a form and other non-nil bodies as JSON; a non-empty token
// becomes the Bearer header. A non-200 response is an *HTTPError.
func Request(ctx context.Context, client *http.Client, method, url, token string, headers map[string]string, body, out any) (http.Header, error) {
	if client == nil {
		client = defaultHTTPClient
	}
	var payload io.Reader
	contentType := ""
	switch b := body.(type) {
	case nil:
	case neturl.Values:
		payload, contentType = strings.NewReader(b.Encode()), "application/x-www-form-urlencoded"
	default:
		data, err := json.Marshal(b)
		if err != nil {
			return nil, fmt.Errorf("encoding request: %w", err)
		}
		payload, contentType = bytes.NewReader(data), "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, method, url, payload)
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if resp.StatusCode != http.StatusOK {
		return resp.Header, &HTTPError{StatusCode: resp.StatusCode, Header: resp.Header, Body: string(data)}
	}
	if err != nil {
		return resp.Header, fmt.Errorf("reading body: %w", err)
	}
	if raw, ok := out.(*[]byte); ok {
		*raw = data
	} else if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.Header, fmt.Errorf("parsing response: %w", err)
		}
	}
	return resp.Header, nil
}

// Percent is a 0-100 "%" gauge with the given percentage remaining.
func Percent(remaining float64, window string) core.Metric {
	used, limit := 100-remaining, 100.0
	return core.Metric{Limit: &limit, Used: &used, Remaining: &remaining, Unit: "%", Window: window}
}

// ReadJSON decodes a JSON file into out and reports whether that worked.
func ReadJSON(path string, out any) bool {
	data, err := os.ReadFile(path)
	return err == nil && json.Unmarshal(data, out) == nil
}

// AnyPathModifiedAfter reports whether any path, or any file beneath a
// directory, has an mtime after since.
func AnyPathModifiedAfter(paths []string, since time.Time) bool {
	errFound := errors.New("found")
	for _, path := range paths {
		if path == "" {
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		if info.ModTime().After(since) {
			return true
		}
		if !info.IsDir() {
			continue
		}
		walkErr := filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if fi, err := d.Info(); err == nil && fi.ModTime().After(since) {
				return errFound
			}
			return nil
		})
		if walkErr == errFound {
			return true
		}
	}
	return false
}

// Base centralizes provider metadata and dashboard configuration.
type Base struct {
	spec       core.ProviderSpec
	HTTPClient *http.Client
}

// NewBase returns the common part of a provider.
func NewBase(spec core.ProviderSpec) Base { return Base{spec: spec} }

// Client returns the configured HTTP client, or the shared 30-second client.
func (b Base) Client() *http.Client {
	if b.HTTPClient != nil {
		return b.HTTPClient
	}
	return defaultHTTPClient
}

func (b Base) ID() string              { return b.spec.ID }
func (b Base) Spec() core.ProviderSpec { return b.spec }

// SanitizeMetricName lowercases name and joins its alphanumeric runs with
// single underscores, for use in metric keys.
func SanitizeMetricName(name string) string {
	var b strings.Builder
	lastUnderscore := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastUnderscore = false
		} else if !lastUnderscore && b.Len() > 0 {
			b.WriteByte('_')
			lastUnderscore = true
		}
	}
	return strings.TrimSuffix(b.String(), "_")
}

// Truncate shortens s to maxLen runes, appending "…" if truncated.
func Truncate(s string, maxLen int) string {
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	if maxLen <= 1 {
		return "…"
	}
	return string(runes[:maxLen-1]) + "…"
}
