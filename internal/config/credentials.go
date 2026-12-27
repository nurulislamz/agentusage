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
	Keys  map[string]string     `json:"keys"`            // account ID → API key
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
	return LoadCredentialsFrom(CredentialsPath())
}

func LoadCredentialsFrom(path string) (Credentials, error) {
	creds := Credentials{Keys: map[string]string{}, OAuth: map[string]OAuthToken{}}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return creds, nil
		}
		return creds, fmt.Errorf("reading credentials: %w", err)
	}
	if err := json.Unmarshal(data, &creds); err != nil {
		return Credentials{Keys: map[string]string{}, OAuth: map[string]OAuthToken{}}, fmt.Errorf("parsing credentials %s: %w", path, err)
	}
	creds.Keys = normalizeMap(creds.Keys)
	creds.OAuth = normalizeMap(creds.OAuth)
	return creds, nil
}

func normalizeMap[V any](in map[string]V) map[string]V {
	out := make(map[string]V, len(in))
	for accountID, val := range in {
		id := normalizeAccountID(accountID)
		if id == "" {
			continue
		}
		if _, exists := out[id]; !exists || accountID == id {
			out[id] = val
		}
	}
	return out
}

func modifyCredentials(path, accountID string, recoverOnErr bool, mutate func(id string, creds *Credentials) error) error {
	id := normalizeAccountID(accountID)
	if id == "" {
		return fmt.Errorf("account ID is empty")
	}
	credMu.Lock()
	defer credMu.Unlock()

	creds, err := LoadCredentialsFrom(path)
	if err != nil {
		if !recoverOnErr {
			return err
		}
		creds = Credentials{Keys: map[string]string{}, OAuth: map[string]OAuthToken{}}
	}
	if err := mutate(id, &creds); err != nil {
		return err
	}
	return writeCredentials(path, creds)
}

func SaveCredential(accountID, apiKey string) error {
	return SaveCredentialTo(CredentialsPath(), accountID, apiKey)
}

func SaveCredentialTo(path, accountID, apiKey string) error {
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return fmt.Errorf("api key is empty")
	}
	return modifyCredentials(path, accountID, true, func(id string, creds *Credentials) error {
		creds.Keys[id] = apiKey
		return nil
	})
}

func DeleteCredential(accountID string) error {
	return DeleteCredentialFrom(CredentialsPath(), accountID)
}

func DeleteCredentialFrom(path, accountID string) error {
	return modifyCredentials(path, accountID, false, func(id string, creds *Credentials) error {
		delete(creds.Keys, id)
		return nil
	})
}

func SaveOAuthTokenTo(path, accountID string, token OAuthToken) error {
	if strings.TrimSpace(token.AccessToken) == "" {
		return fmt.Errorf("access token is empty")
	}
	return modifyCredentials(path, accountID, false, func(id string, creds *Credentials) error {
		creds.OAuth[id] = token
		return nil
	})
}

// DeleteOAuthToken removes an account's OAuth sign-in. Safe when absent.
func DeleteOAuthToken(accountID string) error {
	return DeleteOAuthTokenFrom(CredentialsPath(), accountID)
}

func DeleteOAuthTokenFrom(path, accountID string) error {
	return modifyCredentials(path, accountID, false, func(id string, creds *Credentials) error {
		delete(creds.OAuth, id)
		return nil
	})
}

func LoadOAuthTokenFrom(path, accountID string) (OAuthToken, bool, error) {
	accountID = normalizeAccountID(accountID)
	if accountID == "" {
		return OAuthToken{}, false, fmt.Errorf("account ID is empty")
	}
	creds, err := LoadCredentialsFrom(path)
	if err != nil {
		return OAuthToken{}, false, err
	}
	t, ok := creds.OAuth[accountID]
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
