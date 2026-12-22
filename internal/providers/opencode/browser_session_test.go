package opencode

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/browserutils/kooky"
	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

// fakeCookieReader is a cookieReader that serves fixed cookies, or
// fails with Err when it is set.
type fakeCookieReader struct {
	Cookies []browserCookie
	Err     error
}

func (f *fakeCookieReader) ReadCookie(_ context.Context, domain, name, browser string) (browserCookie, error) {
	if f.Err != nil {
		return browserCookie{}, f.Err
	}
	domain = strings.TrimPrefix(strings.ToLower(domain), ".")
	for _, c := range f.Cookies {
		cd := strings.TrimPrefix(strings.ToLower(c.Domain), ".")
		if c.Name != name || (cd != domain && !strings.HasSuffix(domain, "."+cd)) {
			continue
		}
		if browser != "" && !strings.EqualFold(c.Source, browser) {
			continue
		}
		return c, nil
	}
	return browserCookie{}, errNoCookieFound
}

func TestLoadOrRefreshBrowserSession_DefaultPath(t *testing.T) {
	// config.ConfigDir reads HOME (APPDATA on Windows), not XDG_CONFIG_HOME:
	// without this the save below lands in the real credentials file.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", home)
	reader := &fakeCookieReader{
		Cookies: []browserCookie{{
			Name:    "sess_id",
			Value:   "val_123",
			Domain:  "test.com",
			Source:  "firefox",
			Expires: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		}},
	}
	acct := core.AccountConfig{
		ID:       "acct_default",
		Provider: "test_prov",
		BrowserCookie: &core.BrowserCookieRef{
			Domain:     "test.com",
			CookieName: "sess_id",
		},
	}

	session, ok, err := loadOrRefreshBrowserSession(context.Background(), acct, reader)
	if err != nil {
		t.Fatalf("loadOrRefreshBrowserSession failed: %v", err)
	}
	if !ok || session.Value != "val_123" {
		t.Fatalf("session = %+v, want val_123", session)
	}
	if stored, ok, _ := config.LoadSessionFrom(filepath.Join(home, ".config", "agentusage", "credentials.json"), "acct_default"); runtime.GOOS != "windows" && (!ok || stored.Value != "val_123") {
		t.Fatalf("session was not saved under the test HOME: %+v ok=%v", stored, ok)
	}
}

func TestLoadOrRefreshBrowserSessionFrom_RefreshesStoredSession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	if err := config.SaveSessionTo(path, "perplexity", config.BrowserSession{
		Domain:        ".perplexity.ai",
		CookieName:    "__Secure-next-auth.session-token",
		Value:         "old-cookie",
		SourceBrowser: "firefox",
		CapturedAt:    "2026-04-30T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}

	reader := &fakeCookieReader{
		Cookies: []browserCookie{{
			Name:    "__Secure-next-auth.session-token",
			Value:   "fresh-cookie",
			Domain:  ".perplexity.ai",
			Source:  "chrome",
			Expires: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
		}},
	}
	acct := core.AccountConfig{
		ID:       "perplexity",
		Provider: "perplexity",
		BrowserCookie: &core.BrowserCookieRef{
			Domain:        ".perplexity.ai",
			CookieName:    "__Secure-next-auth.session-token",
			SourceBrowser: "chrome",
		},
	}

	session, ok, err := loadOrRefreshBrowserSessionFrom(path, context.Background(), acct, reader)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("session not found after refresh")
	}
	if session.Value != "fresh-cookie" {
		t.Fatalf("Value = %q, want fresh-cookie", session.Value)
	}
	if session.SourceBrowser != "chrome" {
		t.Fatalf("SourceBrowser = %q, want chrome", session.SourceBrowser)
	}

	saved, ok, err := config.LoadSessionFrom(path, "perplexity")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("session not saved after refresh")
	}
	if saved.Value != "fresh-cookie" {
		t.Fatalf("saved session value = %q, want fresh-cookie", saved.Value)
	}
}

func TestLoadOrRefreshBrowserSessionFrom_FallsBackToStoredOnNoCookie(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	stored := config.BrowserSession{
		Domain:        ".opencode.ai",
		CookieName:    "auth",
		Value:         "stored-cookie",
		SourceBrowser: "chrome",
		CapturedAt:    "2026-04-30T00:00:00Z",
	}
	if err := config.SaveSessionTo(path, "opencode", stored); err != nil {
		t.Fatal(err)
	}

	reader := &fakeCookieReader{Err: errNoCookieFound}
	acct := core.AccountConfig{
		ID:       "opencode",
		Provider: "opencode",
		BrowserCookie: &core.BrowserCookieRef{
			Domain:        ".opencode.ai",
			CookieName:    "auth",
			SourceBrowser: "chrome",
		},
	}

	session, ok, err := loadOrRefreshBrowserSessionFrom(path, context.Background(), acct, reader)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("expected stored fallback session")
	}
	if session != stored {
		t.Fatalf("session = %+v, want %+v", session, stored)
	}
}

func TestLoadOrRefreshBrowserSessionFrom_FallsBackToStoredOnGeneralError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	stored := config.BrowserSession{
		Domain:        ".opencode.ai",
		CookieName:    "auth",
		Value:         "stored-cookie",
		SourceBrowser: "chrome",
		CapturedAt:    "2026-04-30T00:00:00Z",
	}
	if err := config.SaveSessionTo(path, "opencode", stored); err != nil {
		t.Fatal(err)
	}

	reader := &fakeCookieReader{Err: errors.New("browser locked")}
	acct := core.AccountConfig{
		ID:       "opencode",
		Provider: "opencode",
		BrowserCookie: &core.BrowserCookieRef{
			Domain:        ".opencode.ai",
			CookieName:    "auth",
			SourceBrowser: "chrome",
		},
	}

	session, ok, err := loadOrRefreshBrowserSessionFrom(path, context.Background(), acct, reader)
	if err != nil {
		t.Fatal(err)
	}
	if !ok || session.Value != "stored-cookie" {
		t.Fatalf("expected stored fallback session, got %+v", session)
	}
}

func TestLoadOrRefreshBrowserSessionFrom_UsesStoredRefWhenAccountMissingBrowserCookie(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	if err := config.SaveSessionTo(path, "perplexity", config.BrowserSession{
		Domain:        ".perplexity.ai",
		CookieName:    "__Secure-next-auth.session-token",
		Value:         "stored-cookie",
		SourceBrowser: "safari",
	}); err != nil {
		t.Fatal(err)
	}

	reader := &fakeCookieReader{
		Cookies: []browserCookie{{
			Name:   "__Secure-next-auth.session-token",
			Value:  "fresh-cookie",
			Domain: ".perplexity.ai",
			Source: "safari",
		}},
	}
	acct := core.AccountConfig{ID: "perplexity", Provider: "perplexity"}

	session, ok, err := loadOrRefreshBrowserSessionFrom(path, context.Background(), acct, reader)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("expected refreshed session")
	}
	if session.Value != "fresh-cookie" {
		t.Fatalf("Value = %q, want fresh-cookie", session.Value)
	}
}

func TestLoadOrRefreshBrowserSessionFrom_PropagatesReadErrorWithoutStoredFallback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	reader := &fakeCookieReader{Err: errors.New("keychain denied")}
	acct := core.AccountConfig{
		ID:       "perplexity",
		Provider: "perplexity",
		BrowserCookie: &core.BrowserCookieRef{
			Domain:     ".perplexity.ai",
			CookieName: "__Secure-next-auth.session-token",
		},
	}

	_, ok, err := loadOrRefreshBrowserSessionFrom(path, context.Background(), acct, reader)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if ok {
		t.Fatal("ok = true, want false")
	}
}

func TestLoadOrRefreshBrowserSessionFrom_MissingRefAndNoStored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	acct := core.AccountConfig{ID: "no_ref"}

	session, ok, err := loadOrRefreshBrowserSessionFrom(path, context.Background(), acct, nil)
	if err != nil {
		t.Fatalf("expected nil error, got %v", err)
	}
	if ok || session.Value != "" {
		t.Fatalf("expected ok=false, got ok=%v session=%+v", ok, session)
	}
}

func TestLoadOrRefreshBrowserSessionFrom_EmptyDomainOrCookie(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	acct := core.AccountConfig{
		ID: "empty_domain",
		BrowserCookie: &core.BrowserCookieRef{
			Domain:     "  ",
			CookieName: "cookie",
		},
	}

	session, ok, err := loadOrRefreshBrowserSessionFrom(path, context.Background(), acct, nil)
	if err != nil {
		t.Fatalf("expected nil error, got %v", err)
	}
	if ok || session.Value != "" {
		t.Fatalf("expected ok=false, got ok=%v", ok)
	}
}

func TestLoadOrRefreshBrowserSessionFrom_NoCookieFoundReturnsFalse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	reader := &fakeCookieReader{Err: errNoCookieFound}
	acct := core.AccountConfig{
		ID: "no_cookie_found",
		BrowserCookie: &core.BrowserCookieRef{
			Domain:     "example.com",
			CookieName: "auth",
		},
	}

	session, ok, err := loadOrRefreshBrowserSessionFrom(path, context.Background(), acct, reader)
	if err != nil {
		t.Fatalf("expected nil error, got %v", err)
	}
	if ok || session.Value != "" {
		t.Fatalf("expected ok=false, got ok=%v", ok)
	}
}

func TestLoadOrRefreshBrowserSessionFrom_SaveError(t *testing.T) {
	// Use an uncreatable path (e.g. filename under a non-directory)
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "file_as_dir")
	if err := os.WriteFile(filePath, []byte("blocker"), 0o600); err != nil {
		t.Fatal(err)
	}
	invalidPath := filepath.Join(filePath, "invalid", "credentials.json")

	reader := &fakeCookieReader{
		Cookies: []browserCookie{{
			Name:   "auth",
			Value:  "cookie_val",
			Domain: "example.com",
		}},
	}
	acct := core.AccountConfig{
		ID: "save_fail",
		BrowserCookie: &core.BrowserCookieRef{
			Domain:     "example.com",
			CookieName: "auth",
		},
	}

	_, ok, err := loadOrRefreshBrowserSessionFrom(invalidPath, context.Background(), acct, reader)
	if err == nil {
		t.Fatal("expected save error, got nil")
	}
	if ok {
		t.Fatal("expected ok=false on save error")
	}
}

type mockBrowserInfo struct {
	browser  string
	filePath string
}

func (m mockBrowserInfo) Browser() string        { return m.browser }
func (m mockBrowserInfo) Profile() string        { return "Default" }
func (m mockBrowserInfo) IsDefaultProfile() bool { return true }
func (m mockBrowserInfo) FilePath() string       { return m.filePath }

type mockCookieStore struct {
	mockBrowserInfo
	cookies []*kooky.Cookie
	closed  bool
}

func (m *mockCookieStore) SetCookies(_ *url.URL, _ []*http.Cookie) {}
func (m *mockCookieStore) Cookies(_ *url.URL) []*http.Cookie       { return nil }
func (m *mockCookieStore) SubJar(_ context.Context, _ ...kooky.Filter) (http.CookieJar, error) {
	return nil, nil
}
func (m *mockCookieStore) TraverseCookies(filters ...kooky.Filter) kooky.CookieSeq {
	return func(yield func(*kooky.Cookie, error) bool) {
		for _, c := range m.cookies {
			if c != nil {
				passes := true
				for _, f := range filters {
					if f != nil && !f.Filter(c) {
						passes = false
						break
					}
				}
				if !passes {
					continue
				}
			}
			if !yield(c, nil) {
				return
			}
		}
	}
}
func (m *mockCookieStore) Close() error {
	m.closed = true
	return nil
}

func TestNormalizeDomain(t *testing.T) {
	cases := map[string]string{
		"example.com":   "example.com",
		".example.com":  "example.com",
		"  Example.Com": "example.com",
		"":              "",
	}
	for in, want := range cases {
		if got := normalizeDomain(in); got != want {
			t.Errorf("normalizeDomain(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMatches(t *testing.T) {
	cases := []struct {
		cookieDomain string
		lookupDomain string
		want         bool
	}{
		// Bare domain, no leading dot — exact match only.
		{"opencode.ai", "opencode.ai", true},
		{"opencode.ai", "console.opencode.ai", false},
		{"opencode.ai", ".opencode.ai", true},

		// Leading-dot domain — covers the bare host and any subdomain.
		{".opencode.ai", "opencode.ai", true},
		{".opencode.ai", "console.opencode.ai", true},
		{".opencode.ai", "deep.console.opencode.ai", true},
		{".opencode.ai", "evil-opencode.ai", false},

		// Non-matching.
		{"opencode.ai", "perplexity.ai", false},

		// Case-insensitive.
		{".OpenCode.AI", "opencode.ai", true},

		// Empty inputs.
		{"", "opencode.ai", false},
		{".opencode.ai", "", false},
	}
	for _, tc := range cases {
		if got := matches(tc.cookieDomain, tc.lookupDomain); got != tc.want {
			t.Errorf("matches(%q, %q) = %v, want %v", tc.cookieDomain, tc.lookupDomain, got, tc.want)
		}
	}
}

func TestCanonicalBrowser(t *testing.T) {
	cases := map[string]string{
		"chromium":           "chrome",
		"google-chrome":      "chrome",
		"Chrome":             "chrome",
		"firefox":            "firefox",
		"Mozilla Firefox":    "firefox",
		"safari":             "safari",
		"Microsoft Edge":     "edge",
		"Brave Browser":      "brave",
		"vivaldi":            "vivaldi",
		"opera":              "opera",
		"":                   "",
		"unknown-browser-99": "unknown-browser-99",
	}
	for in, want := range cases {
		if got := canonicalBrowser(in); got != want {
			t.Errorf("canonicalBrowser(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPickStoresForBrowser(t *testing.T) {
	sChrome := &mockCookieStore{mockBrowserInfo: mockBrowserInfo{browser: "chrome"}}
	sFirefox := &mockCookieStore{mockBrowserInfo: mockBrowserInfo{browser: "firefox"}}
	sSafari := &mockCookieStore{mockBrowserInfo: mockBrowserInfo{browser: "safari"}}
	sEdge := &mockCookieStore{mockBrowserInfo: mockBrowserInfo{browser: "edge"}}

	allStores := []kooky.CookieStore{sChrome, nil, sFirefox, sSafari, sEdge}

	// 1. Auto browser (empty string) -> picks only non-keychain stores (firefox, safari)
	autoStores := pickStoresForBrowser(allStores, "")
	if len(autoStores) != 2 {
		t.Fatalf("pickStoresForBrowser(all, \"\") got %d stores, want 2", len(autoStores))
	}
	for _, s := range autoStores {
		bn := canonicalBrowser(s.Browser())
		if bn != "firefox" && bn != "safari" {
			t.Errorf("unexpected store in auto list: %q", bn)
		}
	}

	// 2. Specific browser ("chrome") -> picks only chrome
	chromeStores := pickStoresForBrowser(allStores, "chrome")
	if len(chromeStores) != 1 || canonicalBrowser(chromeStores[0].Browser()) != "chrome" {
		t.Errorf("pickStoresForBrowser(all, 'chrome') = %v, want 1 chrome store", chromeStores)
	}

	// 3. Specific browser ("firefox") -> picks only firefox
	ffStores := pickStoresForBrowser(allStores, "firefox")
	if len(ffStores) != 1 || canonicalBrowser(ffStores[0].Browser()) != "firefox" {
		t.Errorf("pickStoresForBrowser(all, 'firefox') = %v, want 1 firefox store", ffStores)
	}

	// 4. Non-matching browser -> returns empty slice
	noneStores := pickStoresForBrowser(allStores, "opera")
	if len(noneStores) != 0 {
		t.Errorf("pickStoresForBrowser(all, 'opera') = %v, want empty", noneStores)
	}
}

func TestReadFromStores(t *testing.T) {
	now := time.Now()
	olderExp := now.Add(time.Hour)
	fresherExp := now.Add(24 * time.Hour)

	bInfo := mockBrowserInfo{browser: "google-chrome", filePath: "/path/to/Cookies"}

	s1 := &mockCookieStore{
		mockBrowserInfo: bInfo,
		cookies: []*kooky.Cookie{
			{
				Cookie: http.Cookie{
					Name:     "session",
					Value:    "older_val",
					Domain:   ".example.com",
					Path:     "/",
					Expires:  olderExp,
					HttpOnly: true,
					Secure:   true,
				},
				Browser: bInfo,
			},
			nil, // Nil cookie in sequence should be handled safely
			{
				Cookie: http.Cookie{
					Name:    "unrelated",
					Value:   "foo",
					Domain:  ".example.com",
					Expires: fresherExp,
				},
				Browser: bInfo,
			},
		},
	}

	s2 := &mockCookieStore{
		mockBrowserInfo: bInfo,
		cookies: []*kooky.Cookie{
			{
				Cookie: http.Cookie{
					Name:     "session",
					Value:    "fresher_val",
					Domain:   ".example.com",
					Path:     "/",
					Expires:  fresherExp,
					HttpOnly: true,
					Secure:   true,
				},
				Browser: bInfo,
			},
			{
				Cookie: http.Cookie{
					Name:    "session",
					Value:   "wrong_domain",
					Domain:  ".different.com",
					Expires: fresherExp.Add(time.Hour),
				},
				Browser: bInfo,
			},
		},
	}

	stores := []kooky.CookieStore{nil, s1, s2}

	cookie, found := readFromStores(stores, "example.com", "session")
	if !found {
		t.Fatal("readFromStores failed to find matching cookie")
	}
	if cookie.Value != "fresher_val" {
		t.Errorf("cookie.Value = %q, want fresher 'fresher_val'", cookie.Value)
	}
	if cookie.Source != "chrome" {
		t.Errorf("cookie.Source = %q, want canonical 'chrome'", cookie.Source)
	}

	// Non-matching lookup
	_, foundMissing := readFromStores(stores, "example.com", "nonexistent")
	if foundMissing {
		t.Error("expected found=false for missing cookie name")
	}
}

// New() returns a non-nil reader (this is a smoke test — we don't want the
// real kooky scan to run during unit tests because it triggers keychain
// prompts on macOS, but we do verify the constructor doesn't panic).
func TestNewCookieReader(t *testing.T) {
	r := New()
	if r == nil {
		t.Fatal("New returned nil")
	}
}
