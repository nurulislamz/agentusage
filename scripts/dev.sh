#!/usr/bin/env bash
# Rebuild and rerun the TUI whenever a .go file in cmd/ or internal/ changes.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

BIN="./tmp/agentusage-dev"
app_pid=""
watcher_pid=""
watch_fd=""

die() {
  printf 'Error: %s\n' "$*" >&2
  exit 1
}

restore_terminal() {
  # Disable xterm mouse tracking, leave the alternate screen, and show the cursor.
  printf '\033[?1000l\033[?1002l\033[?1003l\033[?1006l\033[?1049l\033[?25h'
  stty sane 2>/dev/null || true
}

stop_app() {
  if [[ -z "${app_pid}" ]]; then
    return 0
  fi
  if kill -0 "$app_pid" 2>/dev/null; then
    kill -TERM "$app_pid" 2>/dev/null || true
    local i=0
    while kill -0 "$app_pid" 2>/dev/null && (( i < 6 )); do
      sleep 0.1
      i=$((i + 1))
    done
    if kill -0 "$app_pid" 2>/dev/null; then
      kill -KILL "$app_pid" 2>/dev/null || true
    fi
  fi
  wait "$app_pid" 2>/dev/null || true
  app_pid=""
}

stop_watcher() {
  if [[ -z "${watcher_pid}" ]]; then
    return 0
  fi
  kill -TERM "$watcher_pid" 2>/dev/null || true
  local i=0
  while kill -0 "$watcher_pid" 2>/dev/null && (( i < 5 )); do
    sleep 0.1
    i=$((i + 1))
  done
  if kill -0 "$watcher_pid" 2>/dev/null; then
    kill -KILL "$watcher_pid" 2>/dev/null || true
  fi
  wait "$watcher_pid" 2>/dev/null || true
  watcher_pid=""
  watch_fd=""
}

cleanup() {
  stop_app
  stop_watcher
  restore_terminal
}

build() {
  printf '\n🔨 Compiling agentUsage...\n'
  local output
  if output="$(go build -o "$BIN" . 2>&1)"; then
    printf '✅ Build succeeded!\n'
    return 0
  fi
  printf '❌ BUILD FAILED:\n'
  printf '──────────────────────────────────────────────────\n'
  printf '%s\n' "$output"
  printf '──────────────────────────────────────────────────\n'
  return 1
}

start_watcher() {
  [[ -d cmd && -d internal ]] || die "cmd/ and internal/ are required"

  coproc {
    exec inotifywait -m -r -q \
      -e close_write,moved_to,modify,create,delete \
      --include '\.go$' \
      cmd internal 2>/dev/null
  }
  # Copy these immediately. Bash unsets COPROC_PID when the coproc exits.
  watcher_pid="$COPROC_PID"
  watch_fd="${COPROC[0]}"
}

# Returns 0 on an event, 1 on timeout. Exits if inotifywait stops.
read_watcher() {
  local timeout="${1:-}"
  local rc=0
  local _line

  if [[ -n "$timeout" ]]; then
    IFS= read -r -t "$timeout" -u "$watch_fd" _line || rc=$?
  else
    IFS= read -r -u "$watch_fd" _line || rc=$?
  fi

  if (( rc == 0 )); then
    return 0
  fi
  if [[ -n "$timeout" ]] && (( rc > 128 )); then
    return 1
  fi
  die "file watcher exited"
}

wait_for_settled_edits() {
  printf '\n==================================================\n'
  printf '  ⚡ EDITS HAPPENING...\n'
  printf '==================================================\n'
  printf '  Changes detected. Waiting for file edits to settle...\n'

  while true; do
    if read_watcher 1.2; then
      printf '  ↻ More edits detected, waiting for changes to settle...\n'
    else
      printf '  ✓ Edits settled.\n'
      break
    fi
  done
}

rebuild_until_ok() {
  while ! build; do
    printf 'Waiting for code edits to fix compiler errors...\n'
    read_watcher
    wait_for_settled_edits
  done
}

if ! command -v inotifywait >/dev/null 2>&1; then
  die "inotifywait is required for dev.sh (install with: sudo apt install inotify-tools)"
fi
command -v go >/dev/null 2>&1 || die "go is required for dev.sh"

trap cleanup EXIT
trap 'exit 0' INT TERM

mkdir -p ./tmp
start_watcher

if [[ ! -e "$BIN" ]]; then
  rebuild_until_ok
fi

while true; do
  restore_terminal
  "$BIN" "$@" &
  app_pid=$!

  edit_occurred=0
  while kill -0 "$app_pid" 2>/dev/null; do
    if read_watcher 0.15; then
      edit_occurred=1
      break
    fi
  done

  if (( edit_occurred == 0 )); then
    wait "$app_pid" 2>/dev/null || true
    app_pid=""
    printf 'Exiting agentUsage dev mode.\n'
    break
  fi

  stop_app
  restore_terminal
  wait_for_settled_edits
  rebuild_until_ok
  printf '🚀 Launching agentUsage...\n'
  sleep 0.3
done
