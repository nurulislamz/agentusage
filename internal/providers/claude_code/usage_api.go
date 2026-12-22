package claude_code

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

type usageResponse struct {
	FiveHour       *usageBucket `json:"five_hour"`
	SevenDay       *usageBucket `json:"seven_day"`
	SevenDaySonnet *usageBucket `json:"seven_day_sonnet"`
	SevenDayOpus   *usageBucket `json:"seven_day_opus"`
	SevenDayCowork *usageBucket `json:"seven_day_cowork"`
}

type usageBucket struct {
	Utilization float64 `json:"utilization"`
	ResetsAt    string  `json:"resets_at"`
}

// fetchUsageAPIWithAuth performs the GET/parse round trip shared by every
// usage-API source: only how the request is authenticated differs between
// them, so callers supply that as a closure over an already-resolved
// credential rather than duplicating the request/response plumbing.
func fetchUsageAPIWithAuth(ctx context.Context, url string, setAuth func(*http.Request)) (*usageResponse, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}
	setAuth(req)
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("API request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("API returned %d: %s", resp.StatusCode, string(body))
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading response: %w", err)
	}

	var usage usageResponse
	if err := json.Unmarshal(body, &usage); err != nil {
		return nil, fmt.Errorf("parsing response: %w", err)
	}

	return &usage, nil
}

// oauthUsageURL is Anthropic's OAuth-scoped usage endpoint. It is a package
// variable rather than a constant so tests can point it at an httptest server.
var oauthUsageURL = "https://api.anthropic.com/api/oauth/usage"

var refreshClaudeCLIFunc = refreshClaudeCodeCLI

// refreshClaudeCodeCLI executes `claude auth status` via the Claude Code CLI.
// When Claude Code checks auth status, it automatically refreshes expired access
// tokens using its refresh token and updates ~/.claude/.credentials.json.
func refreshClaudeCodeCLI(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	ctxTimeout, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	claudePath, err := exec.LookPath("claude")
	if err != nil {
		home, _ := os.UserHomeDir()
		if home != "" {
			fallback := filepath.Join(home, ".local", "bin", "claude")
			if _, statErr := os.Stat(fallback); statErr == nil {
				claudePath = fallback
				err = nil
			}
		}
		if err != nil {
			return fmt.Errorf("claude binary not found: %w", err)
		}
	}

	cmd := exec.CommandContext(ctxTimeout, claudePath, "auth", "status")
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("running claude auth status: %w", err)
	}
	return nil
}

// readClaudeCodeOAuthToken loads the Claude Code CLI's OAuth access token from
// ~/.claude/.credentials.json. When the token has expired it asks the CLI to
// refresh it once (`claude auth status` rewrites the file) before giving up.
func readClaudeCodeOAuthToken() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolving home directory: %w", err)
	}
	credsPath := filepath.Join(home, ".claude", ".credentials.json")

	token, expired, err := loadClaudeCodeOAuthToken(credsPath)
	if err != nil || !expired {
		return token, err
	}
	if refreshClaudeCLIFunc != nil && refreshClaudeCLIFunc(context.Background()) == nil {
		if token, expired, err := loadClaudeCodeOAuthToken(credsPath); err == nil && !expired {
			return token, nil
		}
	}
	return "", fmt.Errorf("Claude Code OAuth token expired (refreshed on next Claude Code use)")
}

// loadClaudeCodeOAuthToken reads the access token and whether it has expired.
func loadClaudeCodeOAuthToken(credsPath string) (token string, expired bool, err error) {
	data, err := os.ReadFile(credsPath)
	if err != nil {
		return "", false, fmt.Errorf("reading Claude Code credentials: %w", err)
	}
	var creds struct {
		ClaudeAiOauth struct {
			AccessToken string `json:"accessToken"`
			ExpiresAt   int64  `json:"expiresAt"` // unix millis
		} `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal(data, &creds); err != nil {
		return "", false, fmt.Errorf("parsing Claude Code credentials: %w", err)
	}
	oauth := creds.ClaudeAiOauth
	if oauth.AccessToken == "" {
		return "", false, fmt.Errorf("no OAuth access token in %s", credsPath)
	}
	return oauth.AccessToken, oauth.ExpiresAt > 0 && time.Now().UnixMilli() >= oauth.ExpiresAt, nil
}

// The 5-hour usage utilization comes from the claude.ai usage API, which is
// slow to reach (cookie extraction + network round-trip). Surfaces that render
// under a tight time budget — the tmux status bar (~800ms self-kill) and the
// Claude Code statusline — cannot afford that fetch on every render. So any
// process that *does* obtain the value (the daemon's 30s poll, a TUI poll, a
// generous-budget render) writes it to a tiny shared cache file, and the
// budget-limited surfaces read it back instead of fetching live.
//
// The file format is intentionally the same shape the statusline has always
// written (`{"pct":..,"ts":..}`) so the cache is shared, not duplicated: a
// write from any surface warms the fallback for all of them.

// usageCacheEntry is the on-disk shape of the shared 5h-usage cache.
type usageCacheEntry struct {
	Pct float64   `json:"pct"`
	TS  time.Time `json:"ts"`
}

// UsageCachePath returns the shared 5h-usage cache file, or "" when the home
// directory cannot be resolved (in which case caching is silently skipped).
func UsageCachePath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".cache", "agentusage", "statusline-5h.json")
}

// WriteFiveHourCache overwrites the shared cache atomically (temp + rename) so
// concurrent readers from parallel render processes can never observe a
// half-written file. Best-effort: any error is swallowed.
func WriteFiveHourCache(pct float64) {
	p := UsageCachePath()
	if p == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	b, err := json.Marshal(usageCacheEntry{Pct: pct, TS: time.Now()})
	if err != nil {
		return
	}
	_ = core.WriteFileAtomic(p, b)
}
