package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSaveAndLoadCredentials(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")

	if err := SaveCredentialTo(path, "openai-personal", "sk-test-key-123"); err != nil {
		t.Fatalf("SaveCredentialTo error: %v", err)
	}
	if err := SaveCredentialTo(path, "anthropic-work", "sk-ant-456"); err != nil {
		t.Fatalf("SaveCredentialTo error: %v", err)
	}

	creds, err := LoadCredentialsFrom(path)
	if err != nil {
		t.Fatalf("LoadCredentialsFrom error: %v", err)
	}

	if len(creds.Keys) != 2 {
		t.Fatalf("keys count = %d, want 2", len(creds.Keys))
	}
	if creds.Keys["openai-personal"] != "sk-test-key-123" {
		t.Errorf("openai key = %q, want sk-test-key-123", creds.Keys["openai-personal"])
	}
	if creds.Keys["anthropic-work"] != "sk-ant-456" {
		t.Errorf("anthropic key = %q, want sk-ant-456", creds.Keys["anthropic-work"])
	}
}

func TestDeleteCredential(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")

	if err := SaveCredentialTo(path, "openai-personal", "sk-test-key-123"); err != nil {
		t.Fatal(err)
	}
	if err := SaveCredentialTo(path, "anthropic-work", "sk-ant-456"); err != nil {
		t.Fatal(err)
	}

	if err := DeleteCredentialFrom(path, "openai-personal"); err != nil {
		t.Fatalf("DeleteCredentialFrom error: %v", err)
	}

	creds, err := LoadCredentialsFrom(path)
	if err != nil {
		t.Fatal(err)
	}

	if len(creds.Keys) != 1 {
		t.Fatalf("keys count = %d, want 1", len(creds.Keys))
	}
	if _, ok := creds.Keys["openai-personal"]; ok {
		t.Error("openai-personal should have been deleted")
	}
	if creds.Keys["anthropic-work"] != "sk-ant-456" {
		t.Errorf("anthropic key = %q, want sk-ant-456", creds.Keys["anthropic-work"])
	}
}

func TestLoadCredentials_FileNotFound(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nonexistent", "credentials.json")

	creds, err := LoadCredentialsFrom(path)
	if err != nil {
		t.Fatalf("expected no error for missing file, got: %v", err)
	}
	if creds.Keys == nil {
		t.Fatal("expected non-nil Keys map")
	}
	if len(creds.Keys) != 0 {
		t.Errorf("expected empty keys, got %d", len(creds.Keys))
	}
}

func TestSaveCredential_CreatesDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "deep", "dir")
	path := filepath.Join(dir, "credentials.json")

	if err := SaveCredentialTo(path, "test-acct", "sk-key-789"); err != nil {
		t.Fatalf("SaveCredentialTo error: %v", err)
	}

	// Verify the file was created
	if _, err := os.Stat(path); os.IsNotExist(err) {
		t.Fatal("credentials file was not created")
	}

	creds, err := LoadCredentialsFrom(path)
	if err != nil {
		t.Fatal(err)
	}
	if creds.Keys["test-acct"] != "sk-key-789" {
		t.Errorf("key = %q, want sk-key-789", creds.Keys["test-acct"])
	}
}

func TestCredentialFilePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file permission test not applicable on Windows")
	}

	path := filepath.Join(t.TempDir(), "credentials.json")

	if err := SaveCredentialTo(path, "test-acct", "sk-secret"); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	perm := info.Mode().Perm()
	if perm != 0o600 {
		t.Errorf("file permissions = %o, want 0600", perm)
	}
}

func TestSaveCredential_OverwritesExisting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")

	if err := SaveCredentialTo(path, "openai-personal", "sk-old-key"); err != nil {
		t.Fatal(err)
	}
	if err := SaveCredentialTo(path, "openai-personal", "sk-new-key"); err != nil {
		t.Fatal(err)
	}

	creds, err := LoadCredentialsFrom(path)
	if err != nil {
		t.Fatal(err)
	}
	if creds.Keys["openai-personal"] != "sk-new-key" {
		t.Errorf("key = %q, want sk-new-key", creds.Keys["openai-personal"])
	}
}

func TestLoadCredentialsFrom_PreservesAccountIDs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	content := `{
  "keys": {
    "openai-auto": "sk-old",
    "openai": "sk-new",
    "gemini-api-auto": "g1",
    "copilot-auto": "c1"
  }
}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	creds, err := LoadCredentialsFrom(path)
	if err != nil {
		t.Fatalf("LoadCredentialsFrom error: %v", err)
	}

	if len(creds.Keys) != 4 {
		t.Fatalf("keys count = %d, want 4", len(creds.Keys))
	}
	if creds.Keys["openai-auto"] != "sk-old" {
		t.Errorf("openai-auto key = %q, want sk-old", creds.Keys["openai-auto"])
	}
	if creds.Keys["openai"] != "sk-new" {
		t.Errorf("openai key = %q, want sk-new", creds.Keys["openai"])
	}
	if creds.Keys["gemini-api-auto"] != "g1" {
		t.Errorf("gemini-api-auto key = %q, want g1", creds.Keys["gemini-api-auto"])
	}
	if creds.Keys["copilot-auto"] != "c1" {
		t.Errorf("copilot-auto key = %q, want c1", creds.Keys["copilot-auto"])
	}
}

func TestDeleteCredentialFrom_RequiresExactAccountID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")

	if err := SaveCredentialTo(path, "openai-auto", "sk-test-key"); err != nil {
		t.Fatalf("SaveCredentialTo error: %v", err)
	}
	if err := DeleteCredentialFrom(path, "openai"); err != nil {
		t.Fatalf("DeleteCredentialFrom error: %v", err)
	}

	creds, err := LoadCredentialsFrom(path)
	if err != nil {
		t.Fatalf("LoadCredentialsFrom error: %v", err)
	}
	if len(creds.Keys) != 1 {
		t.Fatalf("keys count = %d, want 1", len(creds.Keys))
	}
	if got := creds.Keys["openai-auto"]; got != "sk-test-key" {
		t.Fatalf("openai-auto key = %q, want preserved", got)
	}
}

func TestSaveSession_PermissionsAndAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "credentials.json")

	session := BrowserSession{
		Domain:     "claude.ai",
		CookieName: "sessionKey",
		Value:      "sk-ant-session-secret",
	}

	if err := SaveSessionTo(path, "claude_code-personal", session); err != nil {
		t.Fatalf("SaveSessionTo: %v", err)
	}

	loaded, found, err := LoadSessionFrom(path, "claude_code-personal")
	if err != nil {
		t.Fatalf("LoadSessionFrom: %v", err)
	}
	if !found || loaded.Value != session.Value {
		t.Errorf("loaded session = %+v, want %+v", loaded, session)
	}

	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("os.Stat: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("credentials.json permissions = %o, want 0600", perm)
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "credentials.json" {
		t.Errorf("expected only credentials.json in directory, found: %v", entries)
	}
}

func TestSaveAndLoadSession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")

	in := BrowserSession{
		Domain:        ".opencode.ai",
		CookieName:    "auth",
		Value:         "encrypted-jwt-blob-here",
		SourceBrowser: "chrome",
		CapturedAt:    "2026-04-30T12:34:56Z",
		ExpiresAt:     "2026-05-30T12:34:56Z",
	}
	if err := SaveSessionTo(path, "opencode-console", in); err != nil {
		t.Fatalf("SaveSessionTo error: %v", err)
	}

	got, ok, err := LoadSessionFrom(path, "opencode-console")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("session not found after save")
	}
	if got != in {
		t.Errorf("round-trip = %+v, want %+v", got, in)
	}
}

func TestSaveSession_RejectsEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")

	cases := []struct {
		name    string
		acct    string
		session BrowserSession
	}{
		{
			name:    "empty value",
			acct:    "x",
			session: BrowserSession{Domain: ".example.com", CookieName: "auth"},
		},
		{
			name:    "empty domain",
			acct:    "x",
			session: BrowserSession{Value: "v", CookieName: "auth"},
		},
		{
			name:    "empty cookie name",
			acct:    "x",
			session: BrowserSession{Value: "v", Domain: ".example.com"},
		},
		{
			name:    "empty account",
			acct:    "",
			session: BrowserSession{Value: "v", Domain: ".example.com", CookieName: "auth"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := SaveSessionTo(path, tc.acct, tc.session); err == nil {
				t.Error("expected error, got nil")
			}
		})
	}
}

// Sessions and Keys must coexist — saving a session must not blow away
// existing API-key credentials, and vice versa.
func TestSession_CoexistsWithKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")

	if err := SaveCredentialTo(path, "openai", "sk-test"); err != nil {
		t.Fatal(err)
	}
	if err := SaveSessionTo(path, "opencode-console", BrowserSession{
		Domain: ".opencode.ai", CookieName: "auth", Value: "v",
	}); err != nil {
		t.Fatal(err)
	}

	creds, err := LoadCredentialsFrom(path)
	if err != nil {
		t.Fatal(err)
	}
	if creds.Keys["openai"] != "sk-test" {
		t.Errorf("api key lost after session save: %q", creds.Keys["openai"])
	}
	if creds.Sessions["opencode-console"].Value != "v" {
		t.Errorf("session lost: %+v", creds.Sessions["opencode-console"])
	}
}

// Loading a credentials file written before this change (only "keys",
// no "sessions") must succeed and produce an empty sessions map — no
// surprises for users upgrading.
func TestLoadCredentials_LegacyFileMissingSessions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	legacy := `{"keys":{"openai":"sk-test"}}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	creds, err := LoadCredentialsFrom(path)
	if err != nil {
		t.Fatal(err)
	}
	if creds.Keys["openai"] != "sk-test" {
		t.Errorf("legacy api key lost: %q", creds.Keys["openai"])
	}
	if creds.Sessions == nil {
		t.Fatal("Sessions map nil after legacy load — should be initialized")
	}
	if len(creds.Sessions) != 0 {
		t.Errorf("Sessions should be empty for legacy file, got %d", len(creds.Sessions))
	}
}

func TestLoadCredentials_NormalizesSessionAccountIDs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	raw := `{"sessions":{"  perplexity  ":{"domain":".perplexity.ai","cookie_name":"__Secure-next-auth.session-token","value":"cookie"}}}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	session, ok, err := LoadSessionFrom(path, "perplexity")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("normalized session not found")
	}
	if session.Value != "cookie" {
		t.Fatalf("Value = %q, want cookie", session.Value)
	}
}

// File serialization must omit the empty sessions map so legacy consumers
// (or hand-edited files) don't see unfamiliar fields.
func TestSaveCredentials_OmitsEmptySessions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	if err := SaveCredentialTo(path, "openai", "sk-test"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var generic map[string]any
	if err := json.Unmarshal(data, &generic); err != nil {
		t.Fatal(err)
	}
	if _, ok := generic["sessions"]; ok {
		t.Errorf("empty sessions present in serialization: %s", data)
	}
}

// File permissions must be 0o600 — same as before, the new field doesn't
// change the security posture.
func TestSaveSession_FilePermsAre0600(t *testing.T) {
	if runtime.GOOS == "windows" {
		// Go on Windows cannot represent POSIX permission bits: os.Chmod only
		// toggles the read-only attribute and Stat reports 0666/0444, never
		// 0600. Access control on Windows comes from NTFS ACLs on the user
		// profile, not mode bits, so this assertion is meaningless there.
		t.Skip("POSIX file permission bits are not represented on Windows")
	}
	path := filepath.Join(t.TempDir(), "credentials.json")
	if err := SaveSessionTo(path, "opencode-console", BrowserSession{
		Domain: ".opencode.ai", CookieName: "auth", Value: "v",
	}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("perms = %o, want 0o600", got)
	}
}
