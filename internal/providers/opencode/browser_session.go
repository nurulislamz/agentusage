package opencode

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/browserutils/kooky"
	// Registers the Chrome / Firefox / Safari / Edge / Brave stores: kooky is
	// a registry, so FindAllCookieStores only sees browsers imported here.
	_ "github.com/browserutils/kooky/browser/all"
	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

// loadOrRefreshBrowserSession reloads the provider's session cookie from the
// user's chosen browser when possible, falling back to the last stored session
// when browser access is unavailable. This is what lets "log in again in the
// browser" repair a provider on the next poll.
func loadOrRefreshBrowserSession(ctx context.Context, acct core.AccountConfig, reader cookieReader) (config.BrowserSession, bool, error) {
	return loadOrRefreshBrowserSessionFrom(config.CredentialsPath(), ctx, acct, reader)
}

func loadOrRefreshBrowserSessionFrom(path string, ctx context.Context, acct core.AccountConfig, reader cookieReader) (config.BrowserSession, bool, error) {
	stored, ok, err := config.LoadSessionFrom(path, acct.ID)
	if err != nil {
		return config.BrowserSession{}, false, err
	}
	ok = ok && strings.TrimSpace(stored.Value) != ""

	ref := cmp.Or(acct.BrowserCookie, &core.BrowserCookieRef{Domain: stored.Domain, CookieName: stored.CookieName, SourceBrowser: stored.SourceBrowser})
	if strings.TrimSpace(ref.Domain) == "" || strings.TrimSpace(ref.CookieName) == "" {
		return stored, ok, nil
	}
	if reader == nil {
		reader = kookyReader{}
	}
	cookie, err := reader.ReadCookie(ctx, ref.Domain, ref.CookieName, ref.SourceBrowser)
	switch {
	case err == nil:
	case ok:
		return stored, true, nil
	case errors.Is(err, errNoCookieFound):
		return config.BrowserSession{}, false, nil
	default:
		return config.BrowserSession{}, false, err
	}

	fresh := config.BrowserSession{
		Domain:        cookie.Domain,
		CookieName:    cookie.Name,
		Value:         cookie.Value,
		SourceBrowser: core.FirstNonEmpty(cookie.Source, ref.SourceBrowser),
		CapturedAt:    time.Now().UTC().Format(time.RFC3339),
	}
	if !cookie.Expires.IsZero() {
		fresh.ExpiresAt = cookie.Expires.UTC().Format(time.RFC3339)
	}
	if err := config.SaveSessionTo(path, acct.ID, fresh); err != nil {
		return config.BrowserSession{}, false, err
	}
	return fresh, true, nil
}

// browserCookie is the agentusage-internal representation of a browser cookie. We
// don't expose kooky's full type because we never need 95% of it — name,
// value, domain, expiry and source browser are all that matter.
type browserCookie struct {
	Name    string
	Value   string
	Domain  string
	Expires time.Time
	Source  string // "chrome", "firefox", "safari", "edge", "brave"
}

// errNoCookieFound is returned when no matching cookie was found in the
// browser the caller asked us to scan. Callers should treat this as
// "the user is not currently logged into the relevant site in <that browser>".
var errNoCookieFound = errors.New("opencode: no matching browser cookie found")

// cookieReader lets tests swap in a fake for the real browser stores.
type cookieReader interface {
	// ReadCookie returns the freshest cookie matching (domain, name) in one
	// browser's stores. It never fans out to other browsers, which protects
	// the user from a cascade of keyring prompts. An empty browser
	// means only those that need no OS secret (Firefox, Safari).
	ReadCookie(ctx context.Context, domain, name, browser string) (browserCookie, error)
}

type kookyReader struct{}

// matches reports whether a cookie's stored Domain field covers the lookup
// domain, with the same loose-suffix semantics browsers use. ".example.com"
// matches "example.com" and any subdomain; "example.com" (no leading dot)
// matches only "example.com" exactly.
func matches(cookieDomain, lookupDomain string) bool {
	cookieDomain = strings.ToLower(strings.TrimSpace(cookieDomain))
	lookupDomain = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(lookupDomain), "."))
	bare, wildcard := strings.CutPrefix(cookieDomain, ".")
	return lookupDomain != "" && (lookupDomain == bare || wildcard && bare != "" && strings.HasSuffix(lookupDomain, cookieDomain))
}

// canonicalBrowser collapses kooky's `Browser()` strings (which vary across
// versions: "chromium", "google-chrome", "Chrome", etc.) into the small
// canonical set we persist as `BrowserCookieRef.SourceBrowser`.
func canonicalBrowser(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	for _, name := range []string{"firefox", "safari", "edge", "brave", "vivaldi", "opera", "chrom"} {
		if strings.Contains(raw, name) {
			return strings.Replace(name, "chrom", "chrome", 1)
		}
	}
	return raw
}

// readFromStores picks the freshest match for (domain, name). Each store is
// decrypted exactly once — that's the keyring-prompt unit — so
// callers must already have filtered down to a single browser.
func readFromStores(stores []kooky.CookieStore, domain, name string) (best browserCookie, found bool) {
	for _, store := range stores {
		if store == nil {
			continue
		}
		for kc, err := range store.TraverseCookies(kooky.Name(name)) {
			if err != nil || kc == nil || kc.Name != name || !matches(kc.Domain, domain) || (found && !kc.Expires.After(best.Expires)) {
				continue
			}
			best, found = browserCookie{Name: kc.Name, Value: kc.Value, Domain: kc.Domain, Expires: kc.Expires}, true
			if kc.Browser != nil {
				best.Source = canonicalBrowser(kc.Browser.Browser())
			}
		}
	}
	return best, found
}

func (kookyReader) ReadCookie(ctx context.Context, domain, name, browser string) (browserCookie, error) {
	// The first Chrome read goes through the OS keyring, which can hang or
	// wait for the user. 30s allows for a real prompt without stalling a poll.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// Listing the stores decrypts nothing, so it never triggers a prompt.
	all := kooky.FindAllCookieStores(ctx)
	defer func() {
		for _, s := range all {
			if s != nil {
				_ = s.Close()
			}
		}
	}()
	if cookie, ok := readFromStores(pickStoresForBrowser(all, canonicalBrowser(browser)), domain, name); ok {
		return cookie, nil
	}
	return browserCookie{}, errNoCookieFound
}

// pickStoresForBrowser filters the discovered stores down to a single browser,
// or for "" to those that need no OS secret to decrypt (Firefox, Safari).
func pickStoresForBrowser(all []kooky.CookieStore, browser string) []kooky.CookieStore {
	var out []kooky.CookieStore
	for _, s := range all {
		if s == nil {
			continue
		}
		if name := canonicalBrowser(s.Browser()); name == browser || browser == "" && (name == "firefox" || name == "safari") {
			out = append(out, s)
		}
	}
	return out
}
