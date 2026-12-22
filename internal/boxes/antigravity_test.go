package boxes

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInspectBox_Status(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Initialized: profile directory with no credentials.
	if err := os.MkdirAll(filepath.Join(dir, "zebra", ".gemini"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Ready: valid antigravity token.
	write("alpha/.gemini/antigravity-cli/antigravity-oauth-token", `{"token":{"access_token":"ya29.mock"}}`)
	// Authenticated: token file present but without an access token.
	write("gamma/.gemini/antigravity-cli/antigravity-oauth-token", `{}`)
	// Authenticated: legacy oauth file.
	write("beta/.gemini/oauth_creds.json", `{}`)

	cases := []struct {
		name        string
		status      AntigravityBoxStatus
		tokenStatus string
	}{
		{"zebra", StatusInitialized, ""},
		{"alpha", StatusReady, "ready"},
		{"gamma", StatusAuthenticated, "token present"},
		{"beta", StatusAuthenticated, "legacy oauth"},
	}
	for _, tc := range cases {
		box := InspectBox(dir, tc.name)
		if box.Status != tc.status || box.TokenStatus != tc.tokenStatus {
			t.Errorf("%s: status=%q token=%q, want %q %q", tc.name, box.Status, box.TokenStatus, tc.status, tc.tokenStatus)
		}
		if box.AccountID != "antigravity-"+tc.name {
			t.Errorf("%s: account id = %q", tc.name, box.AccountID)
		}
	}
}
