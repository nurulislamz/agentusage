package gemini_cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFindGeminiSessionFiles_LegacyAndModernLayouts(t *testing.T) {
	tmp := t.TempDir()

	// Legacy layout: <tmp>/<uuid>/session-XYZ.json
	legacyDir := filepath.Join(tmp, "uuid-legacy")
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatalf("mkdir legacy: %v", err)
	}
	legacyPath := filepath.Join(legacyDir, "session-abc.json")
	if err := os.WriteFile(legacyPath, []byte(`{"sessionId":"legacy","messages":[]}`), 0o644); err != nil {
		t.Fatalf("write legacy: %v", err)
	}

	// Modern layout: <tmp>/<uuid>/chats/foo.json + chats/foo.jsonl
	chatsDir := filepath.Join(tmp, "uuid-modern", "chats")
	if err := os.MkdirAll(chatsDir, 0o755); err != nil {
		t.Fatalf("mkdir chats: %v", err)
	}
	modernJSON := filepath.Join(chatsDir, "foo.json")
	if err := os.WriteFile(modernJSON, []byte(`{"sessionId":"modern-json","messages":[]}`), 0o644); err != nil {
		t.Fatalf("write modern json: %v", err)
	}
	modernJSONL := filepath.Join(chatsDir, "foo.jsonl")
	if err := os.WriteFile(modernJSONL, []byte(`{"sessionId":"modern-jsonl"}`+"\n"), 0o644); err != nil {
		t.Fatalf("write modern jsonl: %v", err)
	}

	// Backup subtree (must be ignored).
	backupDir := filepath.Join(tmp, "uuid-modern", "chats", "backup")
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		t.Fatalf("mkdir backup: %v", err)
	}
	backupPath := filepath.Join(backupDir, "bar.json")
	if err := os.WriteFile(backupPath, []byte(`{"sessionId":"backup","messages":[]}`), 0o644); err != nil {
		t.Fatalf("write backup: %v", err)
	}

	got, err := findGeminiSessionFiles(tmp)
	if err != nil {
		t.Fatalf("findGeminiSessionFiles: %v", err)
	}

	want := map[string]bool{
		legacyPath:  true,
		modernJSON:  true,
		modernJSONL: true,
	}
	for _, p := range got {
		if p == backupPath {
			t.Errorf("backup file should have been skipped, but appeared in results: %s", p)
		}
		delete(want, p)
	}
	if len(want) > 0 {
		t.Errorf("missing expected files: %v (got %v)", want, got)
	}
}

func TestReadGeminiChatJSONL_SkipsHeaders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "foo.jsonl")
	lines := `{"sessionId":"sess-jsonl","startTime":"2026-05-19T10:00:00Z"}
{"id":"m1","type":"user"}
not json
{"id":"m2","type":"model","content":"second"}
`
	if err := os.WriteFile(path, []byte(lines), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	messages, err := readGeminiChat(path)
	if err != nil {
		t.Fatalf("readGeminiChat: %v", err)
	}
	if len(messages) != 2 || string(messages[1].Content) != `"second"` {
		t.Fatalf("messages = %+v, want the two typed records", messages)
	}
}

func TestIsQuotaLimitMessage(t *testing.T) {
	for content, want := range map[string]bool{
		`"Usage limit reached for all Pro models"`:                           true,
		`[{"text":"hi"},{"text":"Access resets. /stats for usage details"}]`: true,
		`[{"text":"hi"},{"functionResponse":"usage limit reached"}]`:         false,
		`"all good"`: false,
		``:           false,
	} {
		if got := isQuotaLimitMessage([]byte(content)); got != want {
			t.Errorf("isQuotaLimitMessage(%s) = %v, want %v", content, got, want)
		}
	}
}
