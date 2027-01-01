#!/usr/bin/env bash
# Tests box.sh with fake tools in a temporary home: ./scripts/box_test.sh
set -uo pipefail

box=$(cd "$(dirname "$0")" && pwd)/box.sh
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export HOME=$work/home XDG_RUNTIME_DIR=$work/run BWRAP_BIN=$work/tools/bwrap PATH=$work/home/.local/bin:$work/tools:/usr/bin:/bin
unset NAME BOX_INSTALL_DIR
mkdir -p "$HOME" "$XDG_RUNTIME_DIR" "$work/tools"
printf '#!/bin/bash\nprintf "[%%s]" "$@"\n' >"$BWRAP_BIN"
for tool in agent agy codex; do printf '#!/bin/sh\n' >"$work/tools/$tool"; done
chmod +x "$work"/tools/*
checks=0 failed=0

# check STATUS TEXT... -- COMMAND... looks for each text in the output, or its
# absence after "!".
check() {
  local want=$1 texts=() out got text
  shift
  while [ "$1" != -- ]; do texts+=("$1") && shift; done
  shift
  out=$("$@" 2>&1)
  got=$?
  checks=$((checks + 1))
  [ $got = "$want" ] || texts+=("exit status $want, not $got")
  for text in "${texts[@]}"; do
    if [[ $text == !* && $out != *"${text#!}"* || $text != !* && $out == *"$text"* ]]; then continue; fi
    failed=$((failed + 1))
    printf 'FAIL: %s\n  want: %s\n  got:  %s\n' "$*" "$text" "$out" >&2
  done
}

# `make box` installs the CLI and passes the command on.
echo '# mine' >"$HOME/.bashrc"
check 0 "Installed agent-box" "export PATH=" "Created Cursor box 'physics'" "Launch with: agent-box physics" -- env PATH=/usr/bin:/bin "$box" add agent-box physics
check 0 '# mine' 'export PATH="$HOME/.local/bin:$PATH"' -- cat "$HOME/.bashrc"
check 0 "!Installed" "!export" "'more' in" -- "$box" cursor more
check 0 "agy-box chaos" -- "$box" add Agy chaos
check 0 "codex-box env" -- env NAME=env "$box" codex-box
check 0 "Usage:" -- "$box"
check 1 "missing box name" -- "$box" add agent-box
check 1 "unknown box kind 'nope'" -- "$box" add nope x
check 1 "unknown box kind ''" -- "$box" rm
check 0 "Installed codex-box -> $work/bin/codex-box" "!export" -- env BOX_INSTALL_DIR="$work/bin" PATH=/usr/bin:/bin "$box" list codex
check 0 "Cursor Boxes" "Antigravity Boxes" "Codex Boxes" "physics              Initialized        $HOME/.agent-containers/physics" -- "$box" list
check 0 "Removed box 'more'" -- "$box" rm cursor-box more
check 0 "does not exist" -- "$box" rm cursor-box more

# States, names and help.
touch "$HOME/.agent-containers/physics/.cursor/cli-config.json" "$HOME/.agy-containers/chaos/.gemini/oauth_creds.json" "$HOME/.codex-containers/env/.codex/config.toml"
mkdir "$HOME/.codex-containers/bare"
check 0 "physics              Configured" "!more" -- agent-box list
check 0 "chaos                Authenticated" -- agy-box ls
check 0 "env                  Configured" "bare                 Ready" -- codex-box -l
check 0 "already exists" -- codex-box add env
check 0 "none yet" -- env HOME="$work/new" "$work/home/.local/bin/agy-box" list
check 0 "Usage:" "cursor-box add" -- cursor-box
check 1 "does not exist (create it with: agy-box add gone)" -- agy-box gone
for name in "" -x .. ../../home a/b; do check 1 "invalid box name '$name'" -- codex-box rm "$name"; done
check 0 "chaos" -- agy-box list

# A box gets the user's skills. Its own files stay, unless they are older.
mkdir -p "$HOME"/.gemini/config/other "$HOME"/.codex/{rules,packages/bin} "$work/skills"
ln -s "$work/skills" "$HOME/.gemini/config/skills"
echo skill >"$work/skills/a"
echo rule >"$HOME/.codex/rules/r"
echo agents >"$HOME/.codex/AGENTS.md"
echo secret >"$HOME/.codex/auth.json"
check 0 "Created" -- agy-box add second
check 0 skill -- cat "$HOME/.agy-containers/second/.gemini/config/skills/a"
check 2 "No such file" -- ls "$HOME/.agy-containers/second/.gemini/config/other"
echo own | tee "$HOME"/.agy-containers/second/.gemini/config/skills/{a,b} >/dev/null
touch -d '1 hour ago' "$work/skills/a" "$HOME/.agy-containers/second/.gemini/config/skills/b"
echo new >"$work/skills/b"
check 0 skill -- cat "$work/skills/a"

# Launching.
home="[--bind][$HOME][$HOME]"
check 0 "[--ro-bind][/][/][--dev][/dev]" "$home" "[--bind][$HOME/.agent-containers/physics/.cursor][$HOME/.cursor]" "[$HOME/.config/cursor]" "[$HOME/.config/Cursor]" "!$XDG_RUNTIME_DIR" \
  "[--setenv][AGENT_CLI_CREDENTIAL_STORE][file]" "[CURSOR_ACCOUNT][physics]" "[--chdir][$PWD][$work/tools/agent][--auto-review][--trust][--approve-mcps][-p][two words]" -- agent-box physics -p "two words"
check 0 "[AGENT_ACCOUNT][physics]" -- cursor-box physics
check 0 "[--dev-bind][/dev][/dev]" "![--dev][/dev]" "$home[--bind][$XDG_RUNTIME_DIR][$XDG_RUNTIME_DIR]" "[--bind][$HOME/.agy-containers/second/.gemini][$HOME/.gemini]" \
  "[--setenv][AGY_CLI_FORCE_FILE_TOKEN_STORAGE][true]" "[AGY_ACCOUNT][second]" "[$work/tools/agy][--dangerously-skip-permissions][go]" -- agy-box second go
check 0 $'own\nnew' -- cat "$HOME"/.agy-containers/second/.gemini/config/skills/{a,b}
check 0 "[--bind][$HOME/.codex-containers/env/.codex][$HOME/.codex][--setenv][CODEX_ACCOUNT][env][--ro-bind][$HOME/.codex/packages][$HOME/.codex/packages]" "[$work/tools/codex][login][--device]" -- codex-box login env --device
check 0 "rule" "agents" -- cat "$HOME"/.codex-containers/env/.codex/{rules/r,AGENTS.md}
check 2 "No such file" -- ls "$HOME/.codex-containers/env/.codex/auth.json"
mkdir "$HOME/.codex/own"
mv "$work/tools/codex" "$HOME/.codex/own/codex"
ln -s "$HOME/.codex/own/codex" "$HOME/.local/bin/codex"
check 0 "[--ro-bind][$HOME/.codex/own][$HOME/.codex/own]" "[$HOME/.local/bin/codex]" -- codex-box env
rm "$work/tools/agy"
check 1 "not installed" -- agy-box second

echo "$checks checks, $failed failed"
[ $failed = 0 ]
