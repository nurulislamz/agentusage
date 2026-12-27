package shared

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRequest_SuccessAndHTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/err" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"nope"}`))
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sk-test" {
			t.Errorf("Authorization = %q, want Bearer sk-test", got)
		}
		_ = json.NewEncoder(w).Encode(map[string]int{"count": 42})
	}))
	defer server.Close()

	var out map[string]int
	if _, err := Request(context.Background(), server.Client(), http.MethodGet, server.URL+"/ok", "sk-test", nil, nil, &out); err != nil {
		t.Fatalf("Request() error = %v", err)
	}
	if out["count"] != 42 {
		t.Fatalf("count = %d, want 42", out["count"])
	}

	_, err := Request(context.Background(), server.Client(), http.MethodGet, server.URL+"/err", "sk-test", nil, nil, &out)
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || !httpErr.Unauthorized() {
		t.Fatalf("err = %v, want 401 HTTPError", err)
	}
}

func TestRequest_ResponseSizeLimit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		buf := make([]byte, 1<<20)
		for range 9 {
			_, _ = w.Write(buf)
		}
	}))
	defer server.Close()

	var out map[string]any
	if _, err := Request(context.Background(), server.Client(), http.MethodGet, server.URL, "sk-test", nil, nil, &out); err == nil {
		t.Error("expected parse error on truncated stream")
	}
}

func TestAnyPathModifiedAfter(t *testing.T) {
	tmpDir := t.TempDir()
	file1 := filepath.Join(tmpDir, "file1.txt")
	if err := os.WriteFile(file1, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if !AnyPathModifiedAfter([]string{file1}, now.Add(-time.Hour)) {
		t.Error("expected true when file modified after past time")
	}
	if AnyPathModifiedAfter([]string{file1}, now.Add(time.Hour)) {
		t.Error("expected false when file modified before future time")
	}
	if AnyPathModifiedAfter([]string{"", filepath.Join(tmpDir, "nonexistent")}, now.Add(-time.Hour)) {
		t.Error("expected false for empty/nonexistent paths")
	}
}

func TestAnyPathModifiedAfter_SeesNestedFileChanges(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "projects", "-home-user")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	session := filepath.Join(project, "session.jsonl")
	if err := os.WriteFile(session, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	for _, p := range []string{session, project, filepath.Join(root, "projects")} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	since := time.Now().Add(-time.Minute)

	if AnyPathModifiedAfter([]string{filepath.Join(root, "projects")}, since) {
		t.Fatal("nothing modified since cutoff, want false")
	}

	if err := os.WriteFile(session, []byte("{}\n{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(root, "projects"), old, old); err != nil {
		t.Fatal(err)
	}
	if !AnyPathModifiedAfter([]string{filepath.Join(root, "projects")}, since) {
		t.Fatal("nested session file was appended, want true")
	}
}

func TestSanitizeMetricName(t *testing.T) {
	for input, want := range map[string]string{
		"gemini-5h":                    "gemini_5h",
		"  Claude 3.7 Sonnet Weekly! ": "claude_3_7_sonnet_weekly",
		"___leading_and_trailing___":   "leading_and_trailing",
		"3P-WEEKLY":                    "3p_weekly",
		"alpha--beta__gamma":           "alpha_beta_gamma",
		"":                             "",
		"--":                           "",
	} {
		if got := SanitizeMetricName(input); got != want {
			t.Errorf("SanitizeMetricName(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestBase_Client(t *testing.T) {
	if got := (Base{}).Client(); got == nil || got.Timeout != 30*time.Second {
		t.Fatalf("default client = %+v, want 30s timeout", got)
	}
	custom := &http.Client{Timeout: 5 * time.Second}
	if got := (Base{HTTPClient: custom}).Client(); got != custom {
		t.Fatalf("custom client mismatch")
	}
}

func TestTruncate(t *testing.T) {
	for _, tc := range []struct {
		input  string
		maxLen int
		want   string
	}{
		{"", 0, ""},
		{"", 5, ""},
		{"hello", 10, "hello"},
		{"hello", 5, "hello"},
		{"hello world", 8, "hello w…"},
		{"hello", 1, "…"},
		{"hello", 0, "…"},
		{"hello", -2, "…"},
		{"👋🌍✨🚀", 4, "👋🌍✨🚀"},
		{"👋🌍✨🚀🎉", 4, "👋🌍✨…"},
		{"Hello世界你好", 8, "Hello世界…"},
	} {
		if got := Truncate(tc.input, tc.maxLen); got != tc.want {
			t.Errorf("Truncate(%q, %d) = %q, want %q", tc.input, tc.maxLen, got, tc.want)
		}
	}
}
