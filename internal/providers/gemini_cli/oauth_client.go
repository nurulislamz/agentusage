package gemini_cli

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sync"
)

// oauthClient is the installed-application OAuth client Gemini CLI uses for
// `gemini auth login`. Refreshing that login's token has to use the same
// client. The values are public (Google ships them inside the CLI) but they
// are Google's, so we read them from the user's Gemini CLI install rather
// than copying them into this repository.
type oauthClient struct {
	id, secret string
}

var (
	oauthClientIDRe     = regexp.MustCompile(`OAUTH_CLIENT_ID\s*=\s*["']([0-9]+-[a-z0-9]+\.apps\.googleusercontent\.com)["']`)
	oauthClientSecretRe = regexp.MustCompile(`OAUTH_CLIENT_SECRET\s*=\s*["'](GOCSPX-[A-Za-z0-9_-]+)["']`)
	oauthClientMarker   = []byte("OAUTH_CLIENT_SECRET")

	errOAuthClientNotFound = errors.New("Gemini CLI OAuth client not found: install Gemini CLI (npm install -g @google/gemini-cli)")

	oauthClientMu     sync.Mutex
	cachedOAuthClient *oauthClient
)

// loadOAuthClient returns Gemini CLI's OAuth client. Tests replace it.
var loadOAuthClient = func() (oauthClient, error) {
	oauthClientMu.Lock()
	defer oauthClientMu.Unlock()
	if cachedOAuthClient != nil {
		return *cachedOAuthClient, nil
	}
	// Only a success is cached, so installing Gemini CLI later is picked up
	// by a long-running daemon.
	for _, dir := range geminiCLIPackageDirs() {
		if c, ok := findOAuthClientIn(dir); ok {
			cachedOAuthClient = &c
			return c, nil
		}
	}
	return oauthClient{}, errOAuthClientNotFound
}

// geminiCLIPackageDirs lists where the @google/gemini-cli npm package may be
// installed, starting from the `gemini` executable on PATH.
func geminiCLIPackageDirs() []string {
	var dirs []string
	seen := map[string]bool{}
	add := func(d string) {
		if d == "" || seen[d] {
			return
		}
		seen[d] = true
		if info, err := os.Stat(d); err == nil && info.IsDir() {
			dirs = append(dirs, d)
		}
	}

	if bin, err := exec.LookPath("gemini"); err == nil {
		// npm, nvm and Homebrew link the executable to
		// <prefix>/node_modules/@google/gemini-cli/bundle/gemini.js.
		if real, err := filepath.EvalSymlinks(bin); err == nil {
			for d := filepath.Dir(real); d != filepath.Dir(d); d = filepath.Dir(d) {
				if filepath.Base(d) == "gemini-cli" && filepath.Base(filepath.Dir(d)) == "@google" {
					add(d)
					break
				}
			}
		}
		// Windows npm puts gemini.cmd beside node_modules.
		add(filepath.Join(filepath.Dir(bin), "node_modules", "@google", "gemini-cli"))
	}

	roots := []string{"/usr/local/lib/node_modules", "/usr/lib/node_modules", "/opt/homebrew/lib/node_modules"}
	if home, err := os.UserHomeDir(); err == nil {
		roots = append(roots,
			filepath.Join(home, ".npm-global", "lib", "node_modules"),
			filepath.Join(home, ".local", "lib", "node_modules"),
		)
	}
	if appData := os.Getenv("APPDATA"); appData != "" {
		roots = append(roots, filepath.Join(appData, "npm", "node_modules"))
	}
	for _, r := range roots {
		add(filepath.Join(r, "@google", "gemini-cli"))
	}
	return dirs
}

// findOAuthClientIn searches a Gemini CLI package for the JavaScript file
// that declares OAUTH_CLIENT_ID and OAUTH_CLIENT_SECRET. Current releases
// ship one esbuild bundle; older ones kept it in @google/gemini-cli-core.
func findOAuthClientIn(pkgDir string) (oauthClient, bool) {
	for _, sub := range []string{
		"bundle",
		"dist",
		filepath.Join("node_modules", "@google", "gemini-cli-core", "dist"),
	} {
		var found oauthClient
		var ok bool
		_ = filepath.WalkDir(filepath.Join(pkgDir, sub), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Ext(path) != ".js" {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil || !bytes.Contains(data, oauthClientMarker) {
				return nil
			}
			found, ok = parseOAuthClient(data)
			if ok {
				return fs.SkipAll
			}
			return nil
		})
		if ok {
			return found, true
		}
	}
	return oauthClient{}, false
}

func parseOAuthClient(src []byte) (oauthClient, bool) {
	id := oauthClientIDRe.FindSubmatch(src)
	secret := oauthClientSecretRe.FindSubmatch(src)
	if id == nil || secret == nil {
		return oauthClient{}, false
	}
	return oauthClient{id: string(id[1]), secret: string(secret[1])}, true
}
