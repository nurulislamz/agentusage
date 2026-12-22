package browsercookies

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/browserutils/kooky"
)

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

func TestCookie_IsExpired(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name string
		c    Cookie
		want bool
	}{
		{"future", Cookie{Expires: now.Add(time.Hour)}, false},
		{"past", Cookie{Expires: now.Add(-time.Hour)}, true},
		{"zero is session-cookie, not expired", Cookie{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.c.IsExpired(); got != tc.want {
				t.Errorf("IsExpired = %v, want %v", got, tc.want)
			}
		})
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
	if cookie.StorePath != "/path/to/Cookies" {
		t.Errorf("cookie.StorePath = %q, want '/path/to/Cookies'", cookie.StorePath)
	}
	if !cookie.HTTPOnly || !cookie.Secure {
		t.Errorf("HTTPOnly=%v Secure=%v, want both true", cookie.HTTPOnly, cookie.Secure)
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
func TestNew_ReturnsReader(t *testing.T) {
	r := New()
	if r == nil {
		t.Fatal("New returned nil")
	}
}

func TestKookyReader_LiveMethods(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	r := &kookyReader{readTimeout: 500 * time.Millisecond}

	// AvailableBrowsers on real reader
	browsers, err := r.AvailableBrowsers(ctx)
	if err != nil {
		t.Logf("AvailableBrowsers returned err: %v", err)
	}
	t.Logf("AvailableBrowsers: %v", browsers)

	// ReadCookie on real reader with non-existent cookie
	_, err = r.ReadCookie(ctx, "nonexistent-domain-test.local", "auth_token", "firefox")
	if !errors.Is(err, ErrNoCookieFound) && err != context.DeadlineExceeded {
		t.Logf("ReadCookie returned unexpected error: %v", err)
	}

	// ReadCookie with auto browser ("")
	_, err = r.ReadCookie(ctx, "nonexistent-domain-test.local", "auth_token", "")
	if !errors.Is(err, ErrNoCookieFound) && err != context.DeadlineExceeded {
		t.Logf("ReadCookie (auto) returned unexpected error: %v", err)
	}
}
