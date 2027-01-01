#!/usr/bin/env bash
# A box is a separate profile of a CLI, to stay signed in to several accounts.
# `make box` runs this file as box.sh. That installs it as agent-box (and
# cursor-box), agy-box or codex-box, which make, list, remove and launch boxes.
set -euo pipefail

die() {
  echo "Error: $*" >&2
  exit 1
}

self=$(basename "$0")
signed=() configured=() # files that tell a box's state
shared=()               # what a box copies from the user's own profile
dev=(--dev /dev)
case $self in
  agent-box | cursor-box)
    label=Cursor boxes=$HOME/.agent-containers tool=agent folder=.cursor
    signed=(.config/cursor/auth.json)
    configured=(.cursor/cli-config.json .cursor/agent-cli-state.json)
    ;;
  agy-box)
    label=Antigravity boxes=$HOME/.agy-containers tool=agy folder=.gemini/antigravity-cli
    signed=(.gemini/{oauth_creds,gemini-credentials}.json .gemini/antigravity-cli/antigravity-oauth-token{,-unified})
    shared=(.gemini/config/{workflows,global_workflows,skills,agents,rules} .gemini/antigravity-cli/builtin)
    dev=(--dev-bind /dev /dev)
    ;;
  codex-box)
    label=Codex boxes=$HOME/.codex-containers tool=codex folder=.codex
    signed=(.codex/auth.json auth.json)
    configured=(.codex/config.toml config.toml)
    shared=(.codex/{skills,rules,AGENTS.md})
    ;;
  *)
    # box.sh [add] KIND NAME, box.sh list [KIND], box.sh rm KIND NAME
    command=add
    case ${1:-help} in
      add | list | ls | rm | remove | delete) command=$1 && shift ;;
      -h | --help | help)
        echo "Usage:
  make box KIND NAME=<name>      Create a box, and install its CLI in ~/.local/bin
  make box-list [KIND]
  make box-rm KIND NAME=<name>

KIND is agent-box (Cursor), agy-box (Antigravity) or codex-box (Codex)."
        exit
        ;;
    esac
    name=${2:-${NAME:-}}
    kind=${1:-}
    case ${kind,,} in
      agent-box | agent | cursor-box | cursor) kinds=(agent-box) ;;
      agy-box | agy | antigravity) kinds=(agy-box) ;;
      codex-box | codex) kinds=(codex-box) ;;
      *)
        [[ $command == l* && -z $kind ]] || die "unknown box kind '$kind' (try agent-box, agy-box, codex-box)"
        kinds=(agent-box agy-box codex-box)
        ;;
    esac
    [[ $command == l* || -n $name ]] || die "missing box name (make box <kind> NAME=<name>)"
    bin=${BOX_INSTALL_DIR:-$HOME/.local/bin}
    mkdir -p "$bin"
    for kind in "${kinds[@]}"; do
      if ! cmp -s "$0" "$bin/$kind"; then
        install -m 755 "$0" "$bin/$kind"
        echo "Installed $kind -> $bin/$kind" >&2
      fi
      [ "$kind" != agent-box ] || ln -sf agent-box "$bin/cursor-box"
    done
    if [[ $bin == "$HOME/.local/bin" && :$PATH: != *":$bin:"* ]]; then
      echo "If it is not found in this shell, run: export PATH=\"$bin:\$PATH\"" >&2
      for rc in "$HOME/.bashrc" "$HOME/.zshrc"; do
        if [ -f "$rc" ] && ! grep -q HOME/.local/bin "$rc"; then
          printf '\n# agentusage box CLIs\nexport PATH="$HOME/.local/bin:$PATH"\n' >>"$rc"
        fi
      done
    fi
    for kind in "${kinds[@]}"; do
      "$bin/$kind" "$command" "$name"
    done
    exit
    ;;
esac

status() {
  local file
  for file in "${signed[@]}"; do [ ! -f "$1/$file" ] || { echo Authenticated && return; }; done
  for file in "${configured[@]}"; do [ ! -f "$1/$file" ] || { echo Configured && return; }; done
  if [ -d "$1/$folder" ]; then echo Initialized; else echo Ready; fi
}

# prepare makes a box's folders and copies the user's skills and rules there,
# except over newer files.
prepare() {
  local path
  mkdir -p "$box/$folder"
  [ $label != Cursor ] || mkdir -p {"$box","$HOME"}/.config/{cursor,Cursor}
  for path in "${shared[@]}"; do
    if [ -e "$HOME/$path" ]; then
      mkdir -p "$(dirname "$box/$path")"
      cp -rHu -T "$HOME/$path" "$box/$path" 2>/dev/null || true
    fi
  done
}

if [[ $self == codex-box && ${1:-} == login ]]; then
  set -- "${2:-}" login "${@:3}" # "codex-box login work" is "codex-box work login"
fi
command=${1:-help}
case $command in
  add | new | create | rm | delete | remove) name=${2:-} ;;
  *) name=$command ;;
esac
[[ $name =~ ^[^-./][^/]*$ || $command =~ ^-(l|h|-list|-help)$ ]] || die "invalid box name '$name' (see $self help)"
box=$boxes/$name

case $command in
  add | new | create)
    if [ -d "$box" ]; then
      echo "Box '$name' already exists ($box)."
    else
      prepare
      printf '%s\n' "Created $label box '$name' in $box" "Launch with: $self $name"
    fi
    exit
    ;;
  list | ls | --list | -l)
    echo "$label Boxes in $boxes:"
    for box in "$boxes"/*/; do
      box=${box%/}
      if [ -d "$box" ]; then
        printf '  %-20s %-18s %s\n' "$(basename "$box")" "$(status "$box")" "$box"
      else
        echo "  (none yet, create one with: $self add <name>)"
      fi
    done
    exit
    ;;
  rm | delete | remove)
    if [ -d "$box" ]; then
      rm -rf "$box"
      echo "Removed box '$name' ($box)"
    else
      echo "Box '$name' does not exist." >&2
    fi
    exit
    ;;
  -h | --help | help)
    echo "Usage:
  $self add <box-name>         Create a new box profile
  $self <box-name> [options]   Launch an existing box
  $self list                   List all boxes
  $self rm <box-name>          Delete a box profile"
    exit
    ;;
esac

[ -d "$box" ] || die "box '$name' does not exist (create it with: $self add $name)"
shift
prepare
tool=$(command -v $tool || echo "$HOME/.local/bin/$tool")
[ -x "$tool" ] || die "the $label CLI is not installed ($tool)"
# On Ubuntu 24.04+, only the distribution's bwrap has an AppArmor profile.
for bwrap in "${BWRAP_BIN:-}" /usr/bin/bwrap "$(command -v bwrap)" /home/linuxbrew/.linuxbrew/bin/bwrap ""; do
  [ ! -x "$bwrap" ] || break
done
[ -n "$bwrap" ] || die "bubblewrap (bwrap) not found"

bind() { mounts+=(--bind "$box/$1" "$HOME/$1"); }
mounts=(--ro-bind / / "${dev[@]}" --proc /proc --bind /tmp /tmp --bind "$HOME" "$HOME")
if [ $label != Cursor ]; then
  runtime=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
  [ ! -d "$runtime" ] || mounts+=(--bind "$runtime" "$runtime")
fi
case $label in
  Cursor)
    bind .cursor && bind .config/cursor && bind .config/Cursor
    mounts+=(--setenv AGENT_CLI_CREDENTIAL_STORE file --setenv CURSOR_ACCOUNT "$name" --setenv AGENT_ACCOUNT "$name")
    set -- --auto-review --trust --approve-mcps "$@"
    ;;
  Antigravity)
    bind .gemini
    # Keep tokens in the bound ~/.gemini tree. Without this, agy prefers the
    # shared OS keyring and every box (and the host) share one login.
    mounts+=(--setenv AGY_CLI_FORCE_FILE_TOKEN_STORAGE true --setenv AGY_ACCOUNT "$name")
    set -- --dangerously-skip-permissions "$@"
    ;;
  Codex)
    bind .codex
    mounts+=(--setenv CODEX_ACCOUNT "$name")
    # The CLI and its plugins may be in the folder that the box replaces.
    for dir in "$HOME"/.codex/{packages,plugins} "$(dirname "$(realpath "$tool")")"; do
      if [[ -d $dir && $dir == "$HOME/.codex/"* ]]; then
        mkdir -p "$box/${dir#"$HOME/"}"
        mounts+=(--ro-bind "$dir" "$dir")
      fi
    done
    ;;
esac
exec "$bwrap" "${mounts[@]}" --setenv HOME "$HOME" --chdir "$PWD" "$tool" "$@"
