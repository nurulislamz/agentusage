# agentUsage

See how much of your AI coding quota is left, across every tool and account, in the terminal or a browser.

![agentUsage dashboard](./assets/dashboard.png)

Supported: Claude Code, Codex, Cursor, Copilot, Gemini CLI, Antigravity, OpenCode, OpenRouter, DeepSeek and Command Code. Installed tools and API keys are detected automatically.

## Install

Linux only. Needs Go 1.25+.

```bash
git clone https://github.com/nurulislamz/agentusage.git
cd agentusage
make install     # installs to ~/.local/bin and sets up the background daemon
```

`agu` is a short alias for `agentusage`.

## Use

```bash
agentusage                       # terminal dashboard
agentusage serve                 # web dashboard on http://127.0.0.1:8080
agentusage serve --demo          # web dashboard with made-up data
agentusage list                  # accounts and box IDs
agentusage get <id>              # quota left, as JSON (5h window)
agentusage get <id> --plain      # just the percentage, e.g. 85%
agentusage get <id> --window weekly
agentusage doctor                # health checks
agentusage doctor --detect       # what was detected, and from where
```

Terminal keys: `j`/`k` move, `r`/`R` refresh one/all, `u` used/left, `t` theme, `/` filter, `q` quit.

Web keys: `j`/`k` move, `r`/`R` refresh one/all, `t` theme, `u` used/left, `/` filter, `p` providers, `?` all shortcuts.

### Sign in to Claude

```bash
agentusage login claude
```

Or press `p` in the web dashboard and click **Re-Auth** next to the account. That also works for Codex, Cursor and Antigravity accounts, including boxes.

Without this, agentusage borrows Claude Code's login, which expires when Claude Code isn't used for a few hours. Quotas that can't be refreshed are marked `STALE` with their age. `agentusage logout` removes the sign-in.

### Run the web dashboard in the background

```bash
agentusage serve --listen 127.0.0.1:8088 --base-path /agentusage --detach
agentusage serve --stop
```

To reach it over Tailscale, add a path. Don't use `tailscale serve reset`, which removes your other paths.

```bash
tailscale serve --bg --https=443 --set-path=/agentusage http://127.0.0.1:8088/agentusage
tailscale serve --https=443 --set-path=/agentusage off    # remove it
```

Listening on anything but localhost needs `AGENTUSAGE_SERVE_TOKEN` (or `--allow-public`).

### Daemon

The daemon polls providers and keeps the latest reading per account. Both dashboards read from it.

```bash
agentusage daemon status
agentusage daemon install        # also: uninstall
agentusage daemon run --verbose  # run in the foreground
```

### Multiple accounts (boxes)

A box is a separate profile of a CLI, so you can stay signed in to several accounts. Needs `bubblewrap`.

```bash
make box agent-box NAME=work     # also: agy-box, codex-box, opencode-box
make box-list
make box-rm agent-box NAME=work
agent-box work                   # launch it
```

If Ubuntu 24.04+ says `bwrap: setting up uid map: Permission denied`, load the AppArmor profile:

```bash
sudo apt install bubblewrap apparmor-profiles apparmor-utils
sudo install -m 0644 /usr/share/apparmor/extra-profiles/bwrap-userns-restrict /etc/apparmor.d/
sudo apparmor_parser -r /etc/apparmor.d/bwrap-userns-restrict
```

## Files and settings

| Path | Contents |
| --- | --- |
| `~/.config/agentusage/settings.json` | Settings ([example](configs/example_settings.json)) |
| `~/.config/agentusage/credentials.json` | API keys and sign-ins, readable only by you |
| `~/.local/state/agentusage/snapshots.json` | Latest quota reading per account |
| `~/.local/state/agentusage/serve.log` | Log for the detached web dashboard |

| Variable | Purpose |
| --- | --- |
| `AGENTUSAGE_DEBUG=1` | Debug logging |
| `AGENTUSAGE_SERVE_TOKEN` | Token for the web dashboard |
| `AGENTUSAGE_SERVE_BASE_PATH` | Same as `--base-path` |

## Development

```bash
make build    # ./bin/agentusage
make test     # all tests, with the race detector
make vet
make lint
make serve    # rebuild, install and restart the detached web dashboard
```

```text
provider.Fetch → daemon → snapshots.json → view.Build → terminal UI / web UI
```

| Package | Job |
| --- | --- |
| `cmd` | Commands (entry point is `main.go`) |
| `internal/core` | Shared types (`UsageSnapshot`, `UsageProvider`) |
| `internal/providers` | One package per provider, listed in `registry.go` |
| `internal/detect` | Finds installed tools and keys |
| `internal/daemon` | Polling and latest-reading JSON store |
| `internal/view` | Turns a snapshot into labels, percentages and badges |
| `internal/tui`, `internal/webserve` | Draw what `internal/view` produces |

Rules for people and coding agents:

- Put formatting in `internal/view`, not in a renderer, so both dashboards match.
- Templates, CSS and JS are embedded in the binary. Rebuild and restart `serve` to see changes; the daemon is a separate process.
- Return a snapshot with `StatusAuth`, `StatusLimited` or `StatusError` for expected failures, and an error only for fatal ones.
- Prefix errors with the provider, e.g. `fmt.Errorf("codex: ...: %w", err)`. Use `*float64` for optional numbers.
- Never log or commit keys, tokens or cookies. `AccountConfig.Token` is never saved to settings.
- Tests use the standard `testing` package, `httptest.NewServer` and `t.TempDir()`. A test that loads or saves config, credentials or state must point `HOME` and `XDG_STATE_HOME` at a temp dir; `XDG_CONFIG_HOME` is ignored, so otherwise it writes the real files.

To add a provider: implement `core.UsageProvider` in `internal/providers/<name>/` with tests, add it to `registry.go`, then add detection in `internal/detect`.

## To do

- Find out why OpenCode usage is slightly off, with a test that shows it.
- Pull down to refresh on mobile.
- Edit accounts from inside the app.

## Security

Report vulnerabilities [privately on GitHub](https://github.com/nurulislamz/agentusage/security/advisories/new), not in a public issue.

## License

[MIT](LICENSE)
