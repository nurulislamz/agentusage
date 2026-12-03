package integrations

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemoveCommandEntries_PreservesUnrelatedBasenameCollisions(t *testing.T) {
	managed := filepath.Join(t.TempDir(), "hooks", "claude-hook.sh")
	userSameName := filepath.Join(t.TempDir(), "user-hooks", "claude-hook.sh")
	userContains := "/usr/local/bin/notify-claude-hook.sh"
	userWrapper := userSameName + ".wrapper"

	managedAlias := filepath.Join(filepath.Dir(managed), ".", "claude-hook.sh")
	entries := []any{
		map[string]any{
			"matcher": "*",
			"hooks": []any{
				map[string]any{"type": "command", "command": userSameName},
				map[string]any{"type": "command", "command": userContains},
				map[string]any{"type": "command", "command": userWrapper},
				map[string]any{"type": "command", "command": managed},
				map[string]any{"type": "command", "command": managedAlias},
			},
		},
	}

	got := removeCommandEntries(entries, managed)
	if len(got) != 1 {
		t.Fatalf("expected 1 matcher entry, got %d", len(got))
	}
	hooks := got[0].(map[string]any)["hooks"].([]any)
	if len(hooks) != 3 {
		t.Fatalf("expected 3 preserved user hooks, got %d: %#v", len(hooks), hooks)
	}
	preserved := map[string]bool{}
	for _, h := range hooks {
		preserved[h.(map[string]any)["command"].(string)] = true
	}
	for _, want := range []string{userSameName, userContains, userWrapper} {
		if !preserved[want] {
			t.Errorf("user hook %q was stripped", want)
		}
	}
	if preserved[managed] {
		t.Errorf("managed hook %q should have been removed", managed)
	}
}

func TestCommandMatchesManagedHook(t *testing.T) {
	target := "/home/u/.config/agentusage/hooks/claude-hook.sh"
	cases := []struct {
		cmd  string
		want bool
	}{
		{target, true},
		{filepath.Join(filepath.Dir(target), ".", "claude-hook.sh"), true},
		{"/home/u/.claude/hooks/claude-hook.sh", false},
		{"notify-claude-hook.sh", false},
		{target + ".wrapper", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := commandMatchesManagedHook(tc.cmd, target); got != tc.want {
			t.Errorf("commandMatchesManagedHook(%q, target) = %v, want %v", tc.cmd, got, tc.want)
		}
	}
}

func TestInstallClaudeCode_PreservesUnrelatedHooks(t *testing.T) {
	root := t.TempDir()
	dirs := testDirs(root)
	def, ok := DefinitionByID(ClaudeCodeID)
	if !ok {
		t.Fatal("ClaudeCodeID definition not found")
	}

	settingsPath := def.ConfigFileFunc(dirs)
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o755); err != nil {
		t.Fatal(err)
	}
	userHook := filepath.Join(root, ".claude", "hooks", "claude-hook.sh")
	notifyHook := filepath.Join(root, "bin", "notify-claude-hook.sh")
	pre := map[string]any{
		"hooks": map[string]any{
			"Stop": []any{
				map[string]any{
					"matcher": "Bash",
					"hooks": []any{
						map[string]any{"type": "command", "command": userHook},
						map[string]any{"type": "command", "command": notifyHook},
					},
				},
			},
			"PostToolUse": []any{
				map[string]any{
					"matcher": "*",
					"hooks": []any{
						map[string]any{"type": "command", "command": userHook + ".wrapper"},
					},
				},
			},
		},
		"permissions": map[string]any{"allow": []any{"Bash"}},
	}
	raw, err := json.MarshalIndent(pre, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settingsPath, append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := Install(def, dirs)
	if err != nil {
		t.Fatalf("Install() error = %v", err)
	}

	configData, err := os.ReadFile(result.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(configData, &cfg); err != nil {
		t.Fatal(err)
	}

	stop := cfg["hooks"].(map[string]any)["Stop"].([]any)
	var stopCmds []string
	for _, entry := range stop {
		for _, hook := range entry.(map[string]any)["hooks"].([]any) {
			stopCmds = append(stopCmds, hook.(map[string]any)["command"].(string))
		}
	}
	if !containsString(stopCmds, userHook) {
		t.Fatalf("Stop lost user hook %q; cmds=%v", userHook, stopCmds)
	}
	if !containsString(stopCmds, notifyHook) {
		t.Fatalf("Stop lost notify hook %q; cmds=%v", notifyHook, stopCmds)
	}
	if !containsString(stopCmds, result.TemplateFile) {
		t.Fatalf("Stop missing managed hook %q; cmds=%v", result.TemplateFile, stopCmds)
	}

	post := cfg["hooks"].(map[string]any)["PostToolUse"].([]any)
	var postCmds []string
	for _, entry := range post {
		for _, hook := range entry.(map[string]any)["hooks"].([]any) {
			postCmds = append(postCmds, hook.(map[string]any)["command"].(string))
		}
	}
	wantWrapper := userHook + ".wrapper"
	if !containsString(postCmds, wantWrapper) {
		t.Fatalf("PostToolUse lost wrapper hook %q; cmds=%v", wantWrapper, postCmds)
	}

	perms, _ := cfg["permissions"].(map[string]any)
	if perms == nil {
		t.Fatal("permissions key was wiped")
	}

	// Detection must require the managed path, not a basename collision.
	st := detectClaudeCodeStatus(dirs)
	if !st.Configured {
		t.Fatal("expected Configured=true after install with managed hook path")
	}
}

func TestDetectClaudeCodeStatus_IgnoresBasenameCollision(t *testing.T) {
	root := t.TempDir()
	dirs := testDirs(root)
	def, ok := DefinitionByID(ClaudeCodeID)
	if !ok {
		t.Fatal("ClaudeCodeID definition not found")
	}

	settingsPath := def.ConfigFileFunc(dirs)
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o755); err != nil {
		t.Fatal(err)
	}
	collision := filepath.Join(root, ".claude", "hooks", "claude-hook.sh")
	cfg := map[string]any{
		"hooks": map[string]any{
			"Stop": []any{
				map[string]any{"matcher": "*", "hooks": []any{
					map[string]any{"type": "command", "command": collision},
				}},
			},
			"SubagentStop": []any{
				map[string]any{"matcher": "*", "hooks": []any{
					map[string]any{"type": "command", "command": collision},
				}},
			},
			"PostToolUse": []any{
				map[string]any{"matcher": "*", "hooks": []any{
					map[string]any{"type": "command", "command": collision},
				}},
			},
		},
	}
	raw, _ := json.MarshalIndent(cfg, "", "  ")
	if err := os.WriteFile(settingsPath, append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}

	st := detectClaudeCodeStatus(dirs)
	if st.Configured {
		t.Fatal("Configured should be false when only a basename-colliding user hook exists")
	}
	if strings.Contains(collision, filepath.Base(def.TargetFileFunc(dirs))) && st.Configured {
		t.Fatal("basename collision incorrectly marked configured")
	}
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}
