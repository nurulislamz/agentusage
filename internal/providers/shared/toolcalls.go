package shared

import (
	"encoding/json"
	"path/filepath"
	"strings"
)

// Helpers for inspecting agent tool-call payloads (Claude Code, Copilot,
// Gemini CLI). Payloads are decoded JSON: maps, slices and strings.

// DecodeToolPayload unmarshals a raw JSON tool payload, returning nil when it
// is empty or malformed.
func DecodeToolPayload(raw json.RawMessage) any {
	var payload any
	if json.Unmarshal(raw, &payload) != nil {
		return nil
	}
	return payload
}

// IsMutatingTool reports whether a tool name looks like it changes files.
func IsMutatingTool(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return false
	}
	for _, verb := range []string{"edit", "write", "create", "delete", "rename", "move", "replace"} {
		if strings.Contains(n, verb) {
			return true
		}
	}
	return false
}

// ExtractToolCommand returns the first shell command found in a payload under
// a command/cmd/script/shell_command key, searching depth-first.
func ExtractToolCommand(payload any) string {
	switch v := payload.(type) {
	case map[string]any:
		for key, child := range v {
			switch strings.ToLower(strings.TrimSpace(key)) {
			case "command", "cmd", "script", "shell_command":
				if s, ok := child.(string); ok {
					return strings.TrimSpace(s)
				}
			}
		}
		for _, child := range v {
			if cmd := ExtractToolCommand(child); cmd != "" {
				return cmd
			}
		}
	case []any:
		for _, child := range v {
			if cmd := ExtractToolCommand(child); cmd != "" {
				return cmd
			}
		}
	}
	return ""
}

// EstimateToolLineDelta estimates lines added/removed by an edit payload from
// old/new text pairs. When countContent is set, whole-file "content" values
// count as added lines too (write/create tools).
func EstimateToolLineDelta(payload any, countContent bool) (added, removed int) {
	firstString := func(m map[string]any, keys ...string) string {
		for _, k := range keys {
			if s, ok := m[k].(string); ok {
				return s
			}
		}
		return ""
	}
	var walk func(v any)
	walk = func(v any) {
		switch value := v.(type) {
		case map[string]any:
			removed += countLines(firstString(value, "old_string", "old_text", "from", "replace"))
			added += countLines(firstString(value, "new_string", "new_text", "to", "with"))
			if countContent {
				if s, ok := value["content"].(string); ok {
					added += countLines(s)
				}
			}
			for _, child := range value {
				walk(child)
			}
		case []any:
			for _, child := range value {
				walk(child)
			}
		}
	}
	walk(payload)
	return added, removed
}

func countLines(text string) int {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0
	}
	return strings.Count(text, "\n") + 1
}

var languageByBase = map[string]string{
	"dockerfile": "docker",
	"makefile":   "make",
}

var languageByExt = map[string]string{
	".go": "go", ".py": "python",
	".ts": "typescript", ".tsx": "typescript",
	".js": "javascript", ".jsx": "javascript",
	".tf": "terraform", ".tfvars": "terraform", ".hcl": "terraform",
	".sh": "shell", ".bash": "shell", ".zsh": "shell", ".fish": "shell",
	".md": "markdown", ".mdx": "markdown",
	".json": "json", ".yml": "yaml", ".yaml": "yaml",
	".sql": "sql", ".rs": "rust", ".java": "java",
	".c": "c", ".h": "c",
	".cc": "cpp", ".cpp": "cpp", ".cxx": "cpp", ".hpp": "cpp",
	".rb": "ruby", ".php": "php", ".swift": "swift",
	".vue": "vue", ".svelte": "svelte", ".toml": "toml", ".xml": "xml",
}

// InferLanguageFromPath maps a file path to a coarse language label, or "".
func InferLanguageFromPath(path string) string {
	p := strings.ToLower(strings.TrimSpace(path))
	if p == "" {
		return ""
	}
	if lang, ok := languageByBase[filepath.Base(p)]; ok {
		return lang
	}
	return languageByExt[filepath.Ext(p)]
}
