package providers

import (
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/antigravity"
	"github.com/nurulislamz/agentusage/internal/providers/claude_code"
	"github.com/nurulislamz/agentusage/internal/providers/codex"
	"github.com/nurulislamz/agentusage/internal/providers/command_code"
	"github.com/nurulislamz/agentusage/internal/providers/copilot"
	"github.com/nurulislamz/agentusage/internal/providers/cursor"
	"github.com/nurulislamz/agentusage/internal/providers/deepseek"
	"github.com/nurulislamz/agentusage/internal/providers/gemini_cli"
	"github.com/nurulislamz/agentusage/internal/providers/opencode"
	"github.com/nurulislamz/agentusage/internal/providers/openrouter"
)

func AllProviders() []core.UsageProvider {
	return []core.UsageProvider{
		opencode.New(),
		gemini_cli.New(),
		antigravity.New(),
		copilot.New(),
		cursor.New(),
		deepseek.New(),
		openrouter.New(),
		claude_code.New(),
		codex.New(),
		command_code.New(),
	}
}
