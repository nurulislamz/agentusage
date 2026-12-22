package boxes

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type AntigravityBoxStatus string

const (
	StatusInitialized   AntigravityBoxStatus = "Initialized"
	StatusAuthenticated AntigravityBoxStatus = "Authenticated"
	StatusReady         AntigravityBoxStatus = "Ready"
)

type AntigravityBox struct {
	Name         string               `json:"name"`
	AccountID    string               `json:"account_id"`
	Path         string               `json:"path"`
	Status       AntigravityBoxStatus `json:"status"`
	TokenFile    string               `json:"token_file,omitempty"`
	TokenStatus  string               `json:"token_status,omitempty"`
	LastModified time.Time            `json:"last_modified,omitempty"`
}

func DefaultContainersDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".agy-containers")
}

func InspectBox(root, name string) AntigravityBox {
	profileDir := filepath.Join(root, name)
	info, err := os.Stat(profileDir)
	var modTime time.Time
	if err == nil {
		modTime = info.ModTime()
	}

	box := AntigravityBox{
		Name:         name,
		AccountID:    "antigravity-" + name,
		Path:         profileDir,
		Status:       StatusInitialized,
		LastModified: modTime,
	}

	tokenPath := filepath.Join(profileDir, ".gemini", "antigravity-cli", "antigravity-oauth-token")
	legacyOauth := filepath.Join(profileDir, ".gemini", "oauth_creds.json")
	legacyGemini := filepath.Join(profileDir, ".gemini", "gemini-credentials.json")

	if fileExists(tokenPath) {
		box.TokenFile = tokenPath
		box.Status = StatusAuthenticated
		if isValidTokenFile(tokenPath) {
			box.Status = StatusReady
			box.TokenStatus = "ready"
		} else {
			box.TokenStatus = "token present"
		}
	} else if fileExists(legacyOauth) {
		box.TokenFile = legacyOauth
		box.Status = StatusAuthenticated
		box.TokenStatus = "legacy oauth"
	} else if fileExists(legacyGemini) {
		box.TokenFile = legacyGemini
		box.Status = StatusAuthenticated
		box.TokenStatus = "gemini creds"
	}

	return box
}

func isValidTokenFile(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return false
	}
	var payload struct {
		Token struct {
			AccessToken string `json:"access_token"`
		} `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return false
	}
	return strings.TrimSpace(payload.Token.AccessToken) != "" || strings.TrimSpace(payload.AccessToken) != ""
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
