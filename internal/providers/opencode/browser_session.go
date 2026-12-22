package opencode

import (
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

	ref := acct.BrowserCookie
	if ref == nil && ok {
		ref = &core.BrowserCookieRef{
			Domain:        stored.Domain,
			CookieName:    stored.CookieName,
			SourceBrowser: stored.SourceBrowser,
		}
	}
	if ref == nil || strings.TrimSpace(ref.Domain) == "" || strings.TrimSpace(ref.CookieName) == "" {
		return stored, ok && strings.TrimSpace(stored.Value) != "", nil
	}

	if reader == nil {
		reader = newCookieReader()
	}
	cookie, err := reader.ReadCookie(ctx, ref.Domain, ref.CookieName, ref.SourceBrowser)
	if err == nil {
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
		if !ok || stored != fresh {
			if saveErr := config.SaveSessionTo(path, acct.ID, fresh); saveErr != nil {
				return config.BrowserSession{}, false, saveErr
			}
		}
		return fresh, true, nil
	}

	if ok && strings.TrimSpace(stored.Value) != "" {
		return stored, true, nil
	}
	if errors.Is(err, errNoCookieFound) {
		return config.BrowserSession{}, false, nil
	}
	return config.BrowserSession{}, false, err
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

// noKeychainBrowsers is the set we can safely scan without triggering an OS
// secret prompt. Used as the auto-fallback when the caller didn't pre-pick
// a browser (rare — the TUI always picks one).
var noKeychainBrowsers = []string{"firefox", "safari"}

// cookieReader is a small surface around kooky for agentusage's needs. The interface
// exists so tests can swap in a fake without spinning up a real browser
// store on disk. The concrete implementation is &kookyReader{}.
type cookieReader interface {
	// ReadCookie returns the freshest cookie matching (domain, name) inside
	// `browser`'s cookie stores. Reads NEVER fan out to other browsers —
	// callers must specify which browser to look in. This is the contract
	// that protects the user from a keychain-prompt cascade on macOS.
	//
	// If browser is empty, the reader scans only browsers that don't
	// require an OS secret (Firefox, Safari). Pass an explicit browser to
	// scan a Chromium-family store.
	ReadCookie(ctx context.Context, domain, name, browser string) (browserCookie, error)
}

// newCookieReader returns the kooky-backed cookieReader. Cookie reads are
// bounded by readTimeout — kooky calls into the OS keychain on first Chrome
// read, which can hang or wait for Touch ID; we never want a poll to stall on
// this. 30s is generous enough for a real prompt-and-approve flow
// and tight enough to fall through to "no cookie found" if something is
// genuinely broken.
func newCookieReader() cookieReader {
	return &kookyReader{readTimeout: 30 * time.Second}
}

type kookyReader struct {
	readTimeout time.Duration
}

// normalizeDomain strips a leading dot so callers can pass either ".example.com"
// or "example.com" and we produce comparable keys. We never re-add the dot
// when matching — the cookie's stored Domain (with or without dot) is matched
// loosely below in matches().
func normalizeDomain(d string) string {
	d = strings.TrimSpace(d)
	d = strings.TrimPrefix(d, ".")
	return strings.ToLower(d)
}

// matches reports whether a cookie's stored Domain field covers the lookup
// domain, with the same loose-suffix semantics browsers use. ".example.com"
// matches "example.com" and any subdomain; "example.com" (no leading dot)
// matches only "example.com" exactly.
func matches(cookieDomain, lookupDomain string) bool {
	cookieDomain = strings.ToLower(strings.TrimSpace(cookieDomain))
	lookupDomain = normalizeDomain(lookupDomain)
	if cookieDomain == "" || lookupDomain == "" {
		return false
	}
	if strings.HasPrefix(cookieDomain, ".") {
		bare := strings.TrimPrefix(cookieDomain, ".")
		return lookupDomain == bare || strings.HasSuffix(lookupDomain, "."+bare)
	}
	return cookieDomain == lookupDomain
}

// canonicalBrowser collapses kooky's `Browser()` strings (which vary across
// versions: "chromium", "google-chrome", "Chrome", etc.) into the small
// canonical set we expose. Predictability matters because we persist the
// chosen value as `BrowserCookieRef.SourceBrowser` and use it as the picker
// key on subsequent connects.
func canonicalBrowser(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	switch {
	case strings.Contains(raw, "firefox"):
		return "firefox"
	case strings.Contains(raw, "safari"):
		return "safari"
	case strings.Contains(raw, "edge"):
		return "edge"
	case strings.Contains(raw, "brave"):
		return "brave"
	case strings.Contains(raw, "vivaldi"):
		return "vivaldi"
	case strings.Contains(raw, "opera"):
		return "opera"
	case strings.Contains(raw, "chrom"):
		return "chrome"
	}
	return raw
}

// readFromStores reads cookies from the given pre-selected stores and picks
// the freshest match for (domain, name). Each store is decrypted exactly
// once — that's the keychain-prompt unit on macOS — so we trust callers to
// have already filtered down to a single browser.
func readFromStores(stores []kooky.CookieStore, domain, name string) (browserCookie, bool) {
	var best browserCookie
	bestSet := false
	for _, store := range stores {
		if store == nil {
			continue
		}
		// TraverseCookies on a single store reads only that store's file;
		// there's no fan-out beyond what we already filtered. The Name
		// filter narrows the in-memory pass; we still re-check below
		// because kooky's filter doesn't know about leading-dot domain
		// matching.
		for kc, err := range store.TraverseCookies(kooky.Name(name)) {
			if err != nil || kc == nil {
				continue
			}
			if kc.Name != name {
				continue
			}
			if !matches(kc.Domain, domain) {
				continue
			}
			source := ""
			if kc.Browser != nil {
				source = canonicalBrowser(kc.Browser.Browser())
			}
			candidate := browserCookie{
				Name:    kc.Name,
				Value:   kc.Value,
				Domain:  kc.Domain,
				Expires: kc.Expires,
				Source:  source,
			}
			if !bestSet || candidate.Expires.After(best.Expires) {
				best = candidate
				bestSet = true
			}
		}
	}
	return best, bestSet
}

func (r *kookyReader) ReadCookie(ctx context.Context, domain, name, browser string) (browserCookie, error) {
	if r.readTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.readTimeout)
		defer cancel()
	}

	browser = canonicalBrowser(browser)

	// Enumerate stores by metadata only — this step DOES NOT decrypt
	// anything, so it never triggers a keychain prompt. We then pick which
	// stores to actually read from.
	all := kooky.FindAllCookieStores(ctx)
	defer func() {
		for _, s := range all {
			if s != nil {
				_ = s.Close()
			}
		}
	}()

	picked := pickStoresForBrowser(all, browser)
	if len(picked) > 0 {
		if cookie, ok := readFromStores(picked, domain, name); ok {
			return cookie, nil
		}
	}

	return browserCookie{}, errNoCookieFound
}

// pickStoresForBrowser filters the discovered stores down to a single browser.
// Empty `browser` means "auto" — pick stores that don't require an OS secret
// to decrypt (Firefox, Safari). For a Chromium-family browser, return only
// that browser's stores so we never cascade keychain prompts.
func pickStoresForBrowser(all []kooky.CookieStore, browser string) []kooky.CookieStore {
	if browser == "" {
		var out []kooky.CookieStore
		for _, b := range noKeychainBrowsers {
			for _, s := range all {
				if s == nil {
					continue
				}
				if canonicalBrowser(s.Browser()) == b {
					out = append(out, s)
				}
			}
		}
		return out
	}

	var out []kooky.CookieStore
	for _, s := range all {
		if s == nil {
			continue
		}
		if canonicalBrowser(s.Browser()) == browser {
			out = append(out, s)
		}
	}
	return out
}
