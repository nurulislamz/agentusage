# agentUsage

See how much of your AI coding quota is left, across every tool and account, in the terminal or a browser.

![agentUsage dashboard](./assets/dashboard.png)

Supported: Claude Code, Codex, Cursor, and Antigravity. Installed tools and boxes are detected automatically.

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

Terminal keys: `h`/`j`/`k`/`l` move (rows and buttons), `tab`/`←`/`→` button, `enter` run, `r`/`R` refresh one/all, `a` re-auth, `s` hide/show, `d` delete, `H` show hidden, `u` used/left, `/` filter, `q` quit.

Web keys: `j`/`k` move, `r`/`R` refresh one/all, `t` theme, `u` used/left, `/` filter, `p` providers, `?` all shortcuts.

### Sign in

```bash
agentusage login claude
agentusage login codex-work      # or any other ID from `agentusage list`
agentusage logout codex-work
```

Or press `p` in the web dashboard and click **Re-Auth** next to the account.

| Tool | Where the numbers come from | Sign-in |
| --- | --- | --- |
| Claude, Codex, Cursor | The provider's own usage API | agentusage's own, renewed automatically |
| Antigravity | `agy usage --json`, as [Google's terms](https://antigravity.google/terms) allow its tokens only in its own tools | agy's |

Until you sign in, agentusage borrows the login of the Claude, Codex or Cursor CLI. It never renews that one, so it stops working when the CLI isn't used for a while. Signing agentusage in doesn't sign in the CLI, or the other way round. Quotas that can't be refreshed are marked `STALE` with their age.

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

An open dashboard polls the providers itself. The daemon does so in the background, so that the numbers are already there when you open one. All of them share `snapshots.json`, and no account is polled twice.

```bash
agentusage daemon status
agentusage daemon install        # also: uninstall
agentusage daemon run --verbose  # run in the foreground
```

### Multiple accounts (boxes)

A box is a separate profile of a CLI, so you can stay signed in to several accounts. Needs `bubblewrap`.

In the web dashboard, open **Providers → +**, choose Codex, Cursor or Antigravity, and name the box. The server creates the profile and installs the box launcher in `~/.local/bin` if missing, then starts agentusage's sign-in. The CLI in the box asks for its own when you first launch it, except for Antigravity, which shares it. Usage appears after the next poll.

```bash
make box agent-box NAME=work     # Cursor; also: agy-box (Antigravity), codex-box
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
| `~/.config/agentusage/credentials.json` | Sign-ins, readable only by you |
| `~/.config/agentusage/themes/*.json` | Your own themes, each one object as in [themes.json](internal/theme/themes.json) |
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
Provider.Fetch → engine ⇄ snapshots.json → view.Build → terminal UI / web UI
```

Both dashboards, `get` and the daemon run the same engine in their own process. A lock on `snapshots.json` lets only one of them poll at a time.

| Package | Job |
| --- | --- |
| `cmd` | Commands (entry point is `main.go`) |
| `internal/core` | Shared types (`Provider`, `AccountConfig`, `UsageSnapshot`) |
| `internal/config` | Settings and sign-ins |
| `internal/providers` | One file per provider, and `detect.go`, which finds installed tools and boxes |
| `internal/engine` | Decides when to poll, and keeps the latest readings |
| `internal/view` | Turns a snapshot into labels, percentages and badges |
| `internal/tui`, `internal/webserve` | Draw what `internal/view` produces |

Rules for people and coding agents:

- Put formatting in `internal/view`, not in a renderer, so both dashboards match.
- Templates, CSS and JS are embedded in the binary. `make serve` rebuilds it, and restarts the web dashboard and the daemon.
- When `Fetch` can't read the numbers, return an error with the snapshot. The last good numbers then stay on show, next to the snapshot's `Status` (`ERROR` if empty) and `Message`.
- Never log or commit keys, tokens or cookies.
- Tests use the standard `testing` package, `httptest.NewServer` and `t.TempDir()`. A test that loads or saves config, credentials or state must point `HOME` and `XDG_STATE_HOME` at a temp dir; `XDG_CONFIG_HOME` is ignored, so otherwise it writes the real files.

To add a provider: write a `core.Provider` in `internal/providers/<name>.go` with tests, add it to `All` in `providers.go`, then find its accounts in `detect.go`.

## To do

- Pull down to refresh on mobile.
- Edit accounts from inside the app.

## Security

Report vulnerabilities [privately on GitHub](https://github.com/nurulislamz/agentusage/security/advisories/new), not in a public issue.

## License

[MIT](LICENSE)
