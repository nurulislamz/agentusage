// Package providers reads quotas from the supported AI tools: one file per
// tool, plus detect.go, which finds the accounts on this machine.
package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

// All lists the supported providers.
var All = []core.Provider{antigravity, cursor, claude, codex}

// Get finds a provider by ID. An unknown one has its ID as name.
func Get(id string) (core.Provider, bool) {
	i := slices.IndexFunc(All, func(p core.Provider) bool { return p.ID == id })
	if i < 0 {
		return core.Provider{ID: id, Name: id}, false
	}
	return All[i], true
}

// signInError means only signing in again helps. It holds the server's error
// code or a description.
type signInError string

func (e signInError) Error() string { return "sign-in needed: " + string(e) }

// httpError is any answer but 200. Its text leaves out the body, which could
// repeat a token.
type httpError struct {
	status int
	body   string
	wait   time.Duration // what Retry-After asked for
}

// Unwrap lets the engine recognise a rate limit.
func (e *httpError) Unwrap() error {
	if e.status == http.StatusTooManyRequests {
		return &core.RateLimited{Wait: e.wait}
	}
	return nil
}

// retryAfter reads the Retry-After header: seconds or a date.
func retryAfter(header string) time.Duration {
	if seconds, err := strconv.Atoi(header); err == nil {
		return time.Duration(seconds) * time.Second
	}
	if date, err := http.ParseTime(header); err == nil {
		return time.Until(date)
	}
	return 0
}

func (e *httpError) Error() string { return fmt.Sprintf("HTTP %d", e.status) }

// httpStatus is the status a request failed with, or 0 when it got no answer.
func httpStatus(err error) int {
	if he := (*httpError)(nil); errors.As(err, &he) {
		return he.status
	}
	return 0
}

// explain adds the start of the answer to an HTTP error, for APIs that say
// there what went wrong.
func explain(err error) error {
	if he := (*httpError)(nil); errors.As(err, &he) {
		return fmt.Errorf("%w: %.300s", err, strings.TrimSpace(he.body))
	}
	return err
}

var httpClient = &http.Client{Timeout: 15 * time.Second}

// request decodes the JSON answer to one HTTP request into out. It sends a GET
// without a body; url.Values go out as a form and anything else as JSON.
func request(ctx context.Context, address, token string, headers map[string]string, body, out any) error {
	method, contentType, payload := http.MethodPost, "application/json", []byte(nil)
	switch b := body.(type) {
	case nil:
		method, contentType = http.MethodGet, ""
	case url.Values:
		contentType, payload = "application/x-www-form-urlencoded", []byte(b.Encode())
	default:
		payload, _ = json.Marshal(b) // plain maps and structs always encode
	}
	req, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(payload))
	if err != nil {
		return err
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
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != http.StatusOK {
		return &httpError{resp.StatusCode, string(data), retryAfter(resp.Header.Get("Retry-After"))}
	}
	if err == nil {
		err = json.Unmarshal(data, out)
	}
	if err != nil {
		return fmt.Errorf("reading the answer: %w", err)
	}
	return nil
}

func readJSON(path string, out any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

// object is a JSON object whose field names and types vary between versions of
// a tool. The getters take alternative names and use the first that fits.
type object map[string]any

func (o object) obj(keys ...string) object {
	for _, key := range keys {
		if v, ok := o[key].(map[string]any); ok {
			return v
		}
	}
	return nil
}

// num reads a number or a numeric string such as "$1,234.50".
func (o object) num(keys ...string) (float64, bool) {
	for _, key := range keys {
		switch v := o[key].(type) {
		case float64:
			return v, true
		case string:
			if f, err := strconv.ParseFloat(strings.NewReplacer("$", "", ",", "").Replace(strings.TrimSpace(v)), 64); err == nil {
				return f, true
			}
		}
	}
	return 0, false
}

func (o object) str(keys ...string) string {
	for _, key := range keys {
		if s, _ := o[key].(string); strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// time reads RFC 3339 or a unix time in seconds or milliseconds.
func (o object) time(keys ...string) time.Time {
	for _, key := range keys {
		if t, err := time.Parse(time.RFC3339, o.str(key)); err == nil {
			return t.UTC()
		}
		if n, ok := o.num(key); ok && n > 1e12 {
			return time.UnixMilli(int64(n)).UTC()
		} else if ok && n > 0 {
			return time.Unix(int64(n), 0).UTC()
		}
	}
	return time.Time{}
}
