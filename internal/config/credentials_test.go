package config

import (
	"os"
	"testing"
)

func TestOAuthTokenRoundTripAndDelete(t *testing.T) {
	setTempHome(t)

	// Missing file loads empty without error.
	creds, err := LoadCredentials()
	if err != nil || len(creds.OAuth) != 0 {
		t.Fatalf("missing credentials = %+v, err=%v", creds, err)
	}

	tok := OAuthToken{AccessToken: "acc-1", RefreshToken: "ref-1", ExpiresAt: "2030-01-01T00:00:00Z", Scope: "user:profile"}
	if err := SaveOAuthToken("claude-code", tok); err != nil {
		t.Fatalf("SaveOAuthToken: %v", err)
	}

	info, err := os.Stat(CredentialsPath())
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("permissions = %o, want 0600", perm)
	}

	got, ok, err := LoadOAuthToken("claude-code")
	if err != nil || !ok || got != tok {
		t.Fatalf("LoadOAuthToken = (%+v, %v, %v), want %+v", got, ok, err, tok)
	}

	if err := DeleteOAuthToken("claude-code"); err != nil {
		t.Fatalf("DeleteOAuthToken: %v", err)
	}
	if _, ok, err := LoadOAuthToken("claude-code"); err != nil || ok {
		t.Fatalf("after delete: ok=%v err=%v", ok, err)
	}
}
