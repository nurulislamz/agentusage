package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nurulislamz/agentusage/internal/core"
)

type Credentials struct {
	OAuth map[string]OAuthToken `json:"oauth,omitempty"` // account ID → agentusage's own OAuth sign-in
}

// OAuthToken stores an OAuth sign-in that agentusage obtained itself (e.g.
// `agentusage login claude`).
type OAuthToken struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	ExpiresAt    string `json:"expires_at,omitempty"`
	Scope        string `json:"scope,omitempty"`
}

var credMu sync.Mutex

func CredentialsPath() string {
	return filepath.Join(ConfigDir(), "credentials.json")
}

func LoadCredentials() (Credentials, error) {
	path := CredentialsPath()
	creds := Credentials{OAuth: map[string]OAuthToken{}}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return creds, nil
		}
		return creds, fmt.Errorf("reading credentials: %w", err)
	}
	if err := json.Unmarshal(data, &creds); err != nil {
		return Credentials{OAuth: map[string]OAuthToken{}}, fmt.Errorf("parsing credentials %s: %w", path, err)
	}
	creds.OAuth = normalizeOAuthMap(creds.OAuth)
	return creds, nil
}

func normalizeOAuthMap(in map[string]OAuthToken) map[string]OAuthToken {
	out := make(map[string]OAuthToken, len(in))
	for accountID, val := range in {
		id := strings.TrimSpace(accountID)
		if id == "" {
			continue
		}
		if _, exists := out[id]; !exists || accountID == id {
			out[id] = val
		}
	}
	return out
}

func modifyCredentials(accountID string, mutate func(id string, creds *Credentials) error) error {
	id := strings.TrimSpace(accountID)
	if id == "" {
		return fmt.Errorf("account ID is empty")
	}
	credMu.Lock()
	defer credMu.Unlock()

	creds, err := LoadCredentials()
	if err != nil {
		return err
	}
	if err := mutate(id, &creds); err != nil {
		return err
	}
	return writeCredentials(CredentialsPath(), creds)
}

func SaveOAuthToken(accountID string, token OAuthToken) error {
	if strings.TrimSpace(token.AccessToken) == "" {
		return fmt.Errorf("access token is empty")
	}
	return modifyCredentials(accountID, func(id string, creds *Credentials) error {
		creds.OAuth[id] = token
		return nil
	})
}

// DeleteOAuthToken removes an account's OAuth sign-in. Safe when absent.
func DeleteOAuthToken(accountID string) error {
	return modifyCredentials(accountID, func(id string, creds *Credentials) error {
		delete(creds.OAuth, id)
		return nil
	})
}

func LoadOAuthToken(accountID string) (OAuthToken, bool, error) {
	id := strings.TrimSpace(accountID)
	if id == "" {
		return OAuthToken{}, false, fmt.Errorf("account ID is empty")
	}
	creds, err := LoadCredentials()
	if err != nil {
		return OAuthToken{}, false, err
	}
	t, ok := creds.OAuth[id]
	return t, ok, nil
}

func writeCredentials(path string, creds Credentials) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating credentials dir: %w", err)
	}
	data, err := json.MarshalIndent(creds, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling credentials: %w", err)
	}
	if err := core.WriteFileAtomic(path, append(data, '\n')); err != nil {
		return fmt.Errorf("writing credentials: %w", err)
	}
	return nil
}
