package integrations

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testDirs(root string) Dirs {
	return Dirs{
		Home:          root,
		ConfigRoot:    filepath.Join(root, ".config"),
		HooksDir:      filepath.Join(root, ".config", "agentusage", "hooks"),
		AgentusageBin: "/usr/local/bin/agentusage",
	}
}

// --- Install tests ---

func TestInstallClaudeCode(t *testing.T) {
	root := t.TempDir()
	dirs := testDirs(root)
	def, ok := DefinitionByID(ClaudeCodeID)
	if !ok {
		t.Fatal("ClaudeCodeID definition not found")
	}

	result, err := Install(def, dirs)
	if err != nil {
		t.Fatalf("Install() error = %v", err)
	}
	if result.Action != "installed" {
		t.Fatalf("result.Action = %q, want %q", result.Action, "installed")
	}
	if result.InstalledVer != IntegrationVersion {
		t.Fatalf("result.InstalledVer = %q, want %q", result.InstalledVer, IntegrationVersion)
	}

	// Verify template file was created with version marker.
	templateData, err := os.ReadFile(result.TemplateFile)
	if err != nil {
		t.Fatalf("read template file: %v", err)
	}
	templateStr := string(templateData)
	if !strings.Contains(templateStr, "agentusage-integration-version: "+IntegrationVersion) {
		t.Fatalf("template missing version marker, got:\n%s", templateStr[:200])
	}
	if strings.Contains(templateStr, "__AGENTUSAGE_INTEGRATION_VERSION__") {
		t.Fatal("template still contains unreplaced version placeholder")
	}
	if strings.Contains(templateStr, "__AGENTUSAGE_BIN_DEFAULT__") {
		t.Fatal("template still contains unreplaced bin placeholder")
	}

	// Verify config was patched correctly.
	configData, err := os.ReadFile(result.ConfigFile)
	if err != nil {
		t.Fatalf("read config file: %v", err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(configData, &cfg); err != nil {
		t.Fatalf("parse config: %v", err)
	}
	hooks, ok := cfg["hooks"].(map[string]any)
	if !ok {
		t.Fatal("config missing hooks key")
	}
	for _, event := range []string{"Stop", "SubagentStop", "PostToolUse"} {
		entries, ok := hooks[event].([]any)
		if !ok || len(entries) == 0 {
			t.Fatalf("config missing hook entries for %s", event)
		}
	}
}

func TestInstallCodex(t *testing.T) {
	root := t.TempDir()
	dirs := testDirs(root)
	def, ok := DefinitionByID(CodexID)
	if !ok {
		t.Fatal("CodexID definition not found")
	}

	result, err := Install(def, dirs)
	if err != nil {
		t.Fatalf("Install() error = %v", err)
	}
	if result.Action != "installed" {
		t.Fatalf("result.Action = %q, want %q", result.Action, "installed")
	}

	writesArtifact := def.WritesArtifact == nil || def.WritesArtifact(dirs)
	if writesArtifact {
		// Verify template (Unix: a codex-notify.sh script is written).
		templateData, err := os.ReadFile(result.TemplateFile)
		if err != nil {
			t.Fatalf("read template file: %v", err)
		}
		if !strings.Contains(string(templateData), "agentusage-integration-version: "+IntegrationVersion) {
			t.Fatal("template missing version marker")
		}
	}

	// Verify config has notify line.
	configData, err := os.ReadFile(result.ConfigFile)
	if err != nil {
		t.Fatalf("read config file: %v", err)
	}
	configStr := string(configData)
	if !strings.Contains(configStr, "notify") {
		t.Fatal("config missing notify line")
	}
	if writesArtifact {
		if !strings.Contains(configStr, "codex-notify.sh") {
			t.Fatal("config missing hook file reference")
		}
	} else {
		// Windows: the agentusage binary is registered directly with the
		// telemetry hook subcommand instead of a script file.
		if !strings.Contains(configStr, "telemetry") || !strings.Contains(configStr, "hook") || !strings.Contains(configStr, "codex") {
			t.Fatalf("config missing binary notify registration: %s", configStr)
		}
	}
}

func TestInstallOpenCode(t *testing.T) {
	root := t.TempDir()
	dirs := testDirs(root)
	def, ok := DefinitionByID(OpenCodeID)
	if !ok {
		t.Fatal("OpenCodeID definition not found")
	}

	result, err := Install(def, dirs)
	if err != nil {
		t.Fatalf("Install() error = %v", err)
	}
	if result.Action != "installed" {
		t.Fatalf("result.Action = %q, want %q", result.Action, "installed")
	}

	// Verify template.
	templateData, err := os.ReadFile(result.TemplateFile)
	if err != nil {
		t.Fatalf("read template file: %v", err)
	}
	if !strings.Contains(string(templateData), "agentusage-integration-version: "+IntegrationVersion) {
		t.Fatal("template missing version marker")
	}

	// Verify config has plugin entry.
	configData, err := os.ReadFile(result.ConfigFile)
	if err != nil {
		t.Fatalf("read config file: %v", err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(configData, &cfg); err != nil {
		t.Fatalf("parse config: %v", err)
	}
	list, ok := cfg["plugin"].([]any)
	if !ok || len(list) == 0 {
		t.Fatal("config missing plugin list")
	}
	wantURL := "file://" + result.TemplateFile
	found := false
	for _, item := range list {
		text, _ := item.(string)
		if text == wantURL {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("plugin list missing %q: %#v", wantURL, list)
	}
}

// --- Uninstall tests ---

// --- Idempotency tests ---

func TestInstallIdempotent(t *testing.T) {
	for _, id := range []ID{ClaudeCodeID, CodexID, OpenCodeID} {
		t.Run(string(id), func(t *testing.T) {
			root := t.TempDir()
			dirs := testDirs(root)
			def, ok := DefinitionByID(id)
			if !ok {
				t.Fatalf("definition not found for %s", id)
			}

			// Install twice.
			result1, err := Install(def, dirs)
			if err != nil {
				t.Fatalf("first Install() error = %v", err)
			}
			result2, err := Install(def, dirs)
			if err != nil {
				t.Fatalf("second Install() error = %v", err)
			}

			// Second install sees the existing version embedded in the artifact
			// file, so the action is "upgraded". Integrations that write no
			// artifact file (e.g. Codex on Windows registers the binary
			// directly) have no on-disk version to detect, so they report
			// "installed" each time.
			writesArtifact := def.WritesArtifact == nil || def.WritesArtifact(dirs)
			wantAction := "upgraded"
			if !writesArtifact {
				wantAction = "installed"
			}
			if result2.Action != wantAction {
				t.Fatalf("second result.Action = %q, want %q", result2.Action, wantAction)
			}

			// Config should not have duplicate entries.
			configData, err := os.ReadFile(result1.ConfigFile)
			if err != nil {
				t.Fatalf("read config: %v", err)
			}

			switch id {
			case ClaudeCodeID:
				var cfg map[string]any
				if err := json.Unmarshal(configData, &cfg); err != nil {
					t.Fatalf("parse config: %v", err)
				}
				hooks, _ := cfg["hooks"].(map[string]any)
				for _, event := range []string{"Stop", "SubagentStop", "PostToolUse"} {
					entries, _ := hooks[event].([]any)
					if len(entries) != 1 {
						t.Fatalf("expected 1 entry for %s, got %d", event, len(entries))
					}
				}
			case CodexID:
				// Count lines that start with "notify" key assignment.
				notifyCount := 0
				for _, line := range strings.Split(string(configData), "\n") {
					trimmed := strings.TrimSpace(line)
					if strings.HasPrefix(trimmed, "notify") && strings.Contains(trimmed, "=") {
						notifyCount++
					}
				}
				if notifyCount != 1 {
					t.Fatalf("expected 1 notify key line, found %d in:\n%s", notifyCount, string(configData))
				}
			case OpenCodeID:
				var cfg map[string]any
				if err := json.Unmarshal(configData, &cfg); err != nil {
					t.Fatalf("parse config: %v", err)
				}
				list, _ := cfg["plugin"].([]any)
				if len(list) != 1 {
					t.Fatalf("expected 1 plugin entry, got %d", len(list))
				}
			}
		})
	}
}

// --- E2E lifecycle test ---

// --- Upgrade tests ---
