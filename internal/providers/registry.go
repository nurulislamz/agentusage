package providers

import (
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/antigravity"
	"github.com/nurulislamz/agentusage/internal/providers/claude_code"
	"github.com/nurulislamz/agentusage/internal/providers/codex"
	"github.com/nurulislamz/agentusage/internal/providers/cursor"
)

func AllProviders() []core.UsageProvider {
	return []core.UsageProvider{
		antigravity.New(),
		cursor.New(),
		claude_code.New(),
		codex.New(),
	}
}
