package claude_code

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/nurulislamz/agentusage/internal/providers/shared"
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

var usageHTTPClient = &http.Client{Timeout: 10 * time.Second}

func fetchUsageAPI(ctx context.Context, token string) (*usageResponse, error) {
	usage := &usageResponse{}
	_, err := shared.Request(ctx, usageHTTPClient, http.MethodGet, oauthUsageURL, token,
		map[string]string{"anthropic-beta": "oauth-2025-04-20"}, nil, usage)
	var httpErr *shared.HTTPError
	if errors.As(err, &httpErr) {
		err = fmt.Errorf("%w: %s", err, shared.Truncate(httpErr.Body, 512))
	}
	return usage, err
}

// oauthUsageURL is Anthropic's OAuth-scoped usage endpoint. It is a package
// variable rather than a constant so tests can point it at an httptest server.
var oauthUsageURL = "https://api.anthropic.com/api/oauth/usage"

var refreshClaudeCLIFunc = refreshClaudeCodeCLI

// refreshClaudeCodeCLI executes `claude auth status` via the Claude Code CLI.
// When Claude Code checks auth status, it automatically refreshes expired access
// tokens using its refresh token and updates ~/.claude/.credentials.json.
func refreshClaudeCodeCLI(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	claudePath, err := exec.LookPath("claude")
	if err != nil {
		home, _ := os.UserHomeDir()
		if claudePath, err = exec.LookPath(filepath.Join(home, ".local", "bin", "claude")); err != nil {
			return fmt.Errorf("claude binary not found: %w", err)
		}
	}
	if err := exec.CommandContext(ctx, claudePath, "auth", "status").Run(); err != nil {
		return fmt.Errorf("running claude auth status: %w", err)
	}
	return nil
}

// readClaudeCodeOAuthToken loads the Claude Code CLI's OAuth access token from
// ~/.claude/.credentials.json. When the token has expired it asks the CLI to
// refresh it once (`claude auth status` rewrites the file) before giving up.
func readClaudeCodeOAuthToken(ctx context.Context) (string, error) {
	token, expired, err := loadClaudeCodeOAuthToken()
	if expired && refreshClaudeCLIFunc(ctx) == nil {
		token, expired, err = loadClaudeCodeOAuthToken()
	}
	if err == nil && expired {
		err = errors.New("Claude Code OAuth token expired (refreshed on next Claude Code use)")
	}
	return token, err
}

// loadClaudeCodeOAuthToken reads the access token and whether it has expired.
func loadClaudeCodeOAuthToken() (token string, expired bool, err error) {
	home, _ := os.UserHomeDir()
	credsPath := filepath.Join(home, ".claude", ".credentials.json")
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
