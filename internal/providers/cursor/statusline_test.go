package cursor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractContainerBox(t *testing.T) {
	tests := []struct {
		path string
		want string
	}{
		{"/home/user/.agent-containers/physics/.cursor/chats/abc/transcript.jsonl", "physics"},
		{"/home/user/.cursor-containers/nurulz/workspace", "nurulz"},
		{"/home/user/.agy-containers/chaos/.gemini", "chaos"},
		{"/Users/me/project", ""},
		{"", ""},
	}

	for _, tt := range tests {
		got := extractContainerBox(tt.path)
		if got != tt.want {
			t.Errorf("extractContainerBox(%q) = %q, want %q", tt.path, got, tt.want)
		}
	}
}

func TestExtractAccountSlug(t *testing.T) {
	tests := []struct {
		email string
		want  string
	}{
		{"physicsxd2izi@gmail.com", "physicsxd2izi"},
		{"nurul.islam@example.com", "nurulislam"},
		{"mohammed19-dev@company.org", "mohammed19-dev"},
		{"", ""},
	}

	for _, tt := range tests {
		got := extractAccountSlug(tt.email)
		if got != tt.want {
			t.Errorf("extractAccountSlug(%q) = %q, want %q", tt.email, got, tt.want)
		}
	}
}

func TestCaptureStatusLine_AutoRouting(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "cursor-status.json")

	line, err := CaptureStatusLine([]byte(sampleCursorStatusLineJSON), mainPath)
	if err != nil {
		t.Fatalf("CaptureStatusLine() error = %v", err)
	}
	if !strings.Contains(line, "Cursor") {
		t.Errorf("rendered line = %q, want Cursor prefix", line)
	}

	// Verify main file was written
	if !fileExists(mainPath) {
		t.Fatalf("main status file %q not created", mainPath)
	}

	// Verify container box file was routed
	physicsPath := filepath.Join(dir, "cursor-physics-status.json")
	if !fileExists(physicsPath) {
		t.Errorf("container routed status file %q not created", physicsPath)
	}

	// Verify slug file was routed
	slugPath := filepath.Join(dir, "cursor-physicsxd2izi-status.json")
	if !fileExists(slugPath) {
		t.Errorf("slug routed status file %q not created", slugPath)
	}
}

func TestCaptureStatusLine_DoesNotAliasSubstringEmailsOntoBoxFiles(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("AGENT_CONTAINER", "")
	t.Setenv("CURSOR_ACCOUNT", "")
	t.Setenv("AGENT_ACCOUNT", "")

	nurulzPath := filepath.Join(dir, "cursor-nurulz-status.json")
	physicsPath := filepath.Join(dir, "cursor-physics-status.json")
	sentinel := []byte(`{"session_id":"box-owned","quota":{"pro":{"remaining_fraction":0.42}}}`)
	if err := os.WriteFile(nurulzPath, sentinel, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(physicsPath, sentinel, 0o600); err != nil {
		t.Fatal(err)
	}

	payloads := []struct {
		email string
		slug  string
	}{
		{email: "nurul.islam@example.com", slug: "nurulislam"},
		{email: "physics-lab@example.com", slug: "physics-lab"},
	}
	for _, p := range payloads {
		raw := []byte(`{
			"cwd": "/tmp/unrelated-project",
			"transcript_path": "/tmp/unrelated-project/transcript.jsonl",
			"workspace": {"current_dir": "/tmp/unrelated-project", "project_dir": "/tmp/unrelated-project"},
			"model": {"display_name": "Composer"},
			"auth_info": {"email": "` + p.email + `"},
			"quota": {"pro": {"remaining_fraction": 0.08}}
		}`)
		if _, err := CaptureStatusLine(raw, filepath.Join(dir, "cursor-status.json")); err != nil {
			t.Fatalf("CaptureStatusLine(%s) error = %v", p.email, err)
		}
		slugPath := filepath.Join(dir, "cursor-"+p.slug+"-status.json")
		if !fileExists(slugPath) {
			t.Fatalf("expected exact slug file %s", slugPath)
		}
	}

	gotNurulz, err := os.ReadFile(nurulzPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotNurulz) != string(sentinel) {
		t.Fatalf("cursor-nurulz-status.json overwritten by substring alias:\n%s", gotNurulz)
	}
	gotPhysics, err := os.ReadFile(physicsPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotPhysics) != string(sentinel) {
		t.Fatalf("cursor-physics-status.json overwritten by substring alias:\n%s", gotPhysics)
	}
}

func TestRenderStatusLine_FormatsCorrectly(t *testing.T) {
	raw := []byte(`{
		"model": {"display_name": "Grok 4.6", "param_summary": "High"},
		"context_window": {"used_percentage": 42.0}
	}`)
	rendered := RenderStatusLine(raw)
	if want := "Cursor · Grok 4.6 (High) · context 42%"; rendered != want {
		t.Errorf("RenderStatusLine() = %q, want %q", rendered, want)
	}
}

func TestRenderStatusLine_MalformedFallsBack(t *testing.T) {
	rendered := RenderStatusLine([]byte(`{malformed`))
	if rendered != "Cursor" {
		t.Errorf("RenderStatusLine() = %q, want fallback 'Cursor'", rendered)
	}
}
