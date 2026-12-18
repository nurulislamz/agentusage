# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What is this project?

OpenUsage is a terminal dashboard (TUI) for monitoring AI coding tool usage and spend. It auto-detects AI tools and API keys on the workstation and displays live data using [Bubble Tea](https://github.com/charmbracelet/bubbletea). Written in Go, requires CGO enabled (for `mattn/go-sqlite3` used by the Cursor provider).

## Commands

```bash
make build          # build binary to ./bin/openusage (includes version ldflags)
make test           # run all tests with -race and coverage
make test-verbose   # verbose test output
make lint           # golangci-lint (skips gracefully if not installed)
make fmt            # go fmt ./...
make vet            # go vet ./...
make run            # go run cmd/openusage/main.go
make demo           # build and run demo with dummy data (for screenshots)
make sync-tools     # regenerate all AI tool configs from canonical template

# Run a single test
go test ./internal/providers/openai/ -run TestFetch -v

# Run provider tests only
go test ./internal/providers/...
```

## Code style

- Standard `gofmt` with `goimports`. Tabs for indentation.
- Import groups (separated by blank lines): stdlib, third-party, internal.
- Bubble Tea aliased as `tea`.
- Errors wrapped with provider prefix: `fmt.Errorf("openai: creating request: %w", err)`.
- Pointer fields for optional numerics: `Limit *float64`.
- JSON tags use `snake_case` with `omitempty` for optional fields.

## Architecture

### Data flow

There are two runtime modes:

**Direct mode** (default):
```
main.go → config.Load() → runDashboard()
  → detect.AutoDetect() → registers providers from providers.AllProviders()
  → polls providers concurrently on a ticker
  → snapshots sent to TUI via tea.Program.Send(SnapshotsMsg)
```

**Daemon mode** (`openusage telemetry`):
```
daemon.Server polls providers → ingests into SQLite (telemetry.Store)
  → TUI connects via daemon.ViewRuntime over unix socket
  → daemon.ReadModel hydrates snapshots from stored events
  → telemetry events deduplicated, mapped to providers via ProviderLinks
```

### Core interface

Every provider implements `core.UsageProvider` (`internal/core/provider.go`):

```go
type UsageProvider interface {
    ID() string
    Describe() ProviderInfo
    Spec() ProviderSpec
    DashboardWidget() DashboardWidget
    DetailWidget() DetailWidget
    Fetch(ctx context.Context, acct AccountConfig) (UsageSnapshot, error)
}
```

- `ProviderSpec` (`provider_spec.go`) bundles auth/setup metadata + widget definitions.
- `DashboardWidget` / `DetailWidget` define how provider metrics render in the TUI.
- Providers are registered in `internal/providers/registry.go` via `AllProviders()`.

### Provider patterns (37 providers)

- **HTTP header probing & REST APIs** (`openai`, `anthropic`, `azure_openai`, `alibaba_cloud`, `groq`, `mistral`, `deepseek`, `moonshot`, `xai`, `zai`, `gemini_api`): Lightweight API requests and rate-limit / balance parsing using shared helpers.
- **Browser-session & cookie auth** (`perplexity`, `opencode`): Direct cookie extraction from browser storage for web console metrics and billing data.
- **Rich API / local hybrid** (`openrouter`, `cursor`): Multiple API endpoints; `cursor` also reads local SQLite DBs (`state.vscdb`) as fallback.
- **Local file readers & agents** (`claude_code`, `codex`, `gemini_cli`, `antigravity`, `ollama`, `amp`, `goose`, `hermes`, `mux`, `droid`, `crush`, `roocode`, `kilocode`, `kiro`, `zed`, `codebuff`, `kimi_cli`, `openclaw`, `pi`, `qwen_cli`, `command_code`): Read local stats/session files, logs, or SQLite databases. `claude_code` computes 5-hour billing blocks and burn rates.
- **CLI subprocess** (`copilot`): Shells out to `gh` CLI commands or standalone `copilot` binary.
- **Plugin/integration** (`opencode`): Reads local session data and container profiles.

### Presentation (`internal/view/`, `internal/tui/`, `internal/webserve/`)

Both dashboards render from one view model:

```
UsageSnapshot → view.Build → view.Account{Gauges, Sections, Trend, Info}
                               ├─ internal/tui      (Bubble Tea list + detail pane)
                               └─ internal/webserve (html/template + htmx, roster + panel)
```

- `internal/view/` turns a snapshot into display-ready data (labels, formatted values, tones, badges) using each provider's `DashboardWidget` (gauge priority, label overrides, hidden metrics). Put formatting rules here, not in a renderer.
- `internal/tui/` is a small Bubble Tea model (`model.go`) and lipgloss renderer (`render.go`). Keys: j/k move, r/R refresh, u used/remaining, t/T theme, / filter, i details, q quit.
- `internal/webserve/` serves the same accounts as HTML (`page.go`, `templates/`, `ui/`) in six layouts: split, matrix, bento, bars, dials, strips (`v` cycles; card layouts open an account in a modal).
- `internal/theme/` holds the colour palettes shared by both (cycled with `t`).

### Daemon & telemetry (`internal/daemon/`, `internal/telemetry/`)

Background data collection system with server/client architecture:
- `daemon.Server` — polls providers on interval, ingests snapshots into SQLite
- `daemon.ViewRuntime` — client-side runtime that connects to daemon over unix socket
- `telemetry.Store` — SQLite-backed event storage with deduplication
- `telemetry.Pipeline` — processes events from multiple sources (collector, hooks, spooling)
- `telemetry.ReadModel` — builds `UsageSnapshot` views from stored events
- `telemetry.ProviderLinks` — maps telemetry source systems to display provider IDs

### Auto-detection (`internal/detect/`)

Scans for installed tools (Cursor, Claude Code, Codex, Copilot, Gemini CLI, Antigravity, OpenCode, Aider, Ollama, Amp, Goose, etc.) and environment variables for API keys. Auto-detected accounts merge with manually configured ones; configured accounts take precedence.

## Key design notes

- CGO is required due to `github.com/mattn/go-sqlite3` (Cursor provider + telemetry store). This affects cross-compilation.
- `AccountConfig.Token` has `json:"-"` — never persisted to config. Providers that need runtime tokens must extract them in `Fetch()`.
- `AccountConfig.Binary` and `AccountConfig.BaseURL` are repurposed for non-API providers (e.g., Binary stores file paths for `claude_code`).
- Config file: `~/.config/openusage/settings.json`. Reference config: `configs/example_settings.json`.
- Debug logging: set `OPENUSAGE_DEBUG=1`.
- API keys are referenced via `api_key_env` in config (env var name), never stored directly.
- CLI uses cobra (`cmd/openusage/main.go`): default command runs dashboard, `telemetry` subcommand runs daemon.

## Testing patterns

- Standard `testing` package, no mocking frameworks.
- Provider tests use `httptest.NewServer` with controlled headers/responses.
- Table-driven tests for type logic (see `core/types_test.go`).
- Config tests use `t.TempDir()` for temp files.
- Telemetry tests use in-memory SQLite stores.

## Adding a new provider

Follow `/add-new-provider <name>`. See the Skills section above for details.
