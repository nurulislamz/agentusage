#!/usr/bin/env bash
# Shared subcommand and bubblewrap helpers for *-box runners.

box_validate_name() {
  local action="$1" name="${2:-}"
  if [ -z "$name" ]; then
    echo "Usage: $CMD $action <box-name>" >&2
    exit 1
  fi
  if [[ "$action" = "add" && "$name" =~ ^- ]]; then
    echo "Error: Invalid box name '$name'" >&2
    exit 1
  fi
}

box_find_bwrap() {
  # Prefer explicit BWRAP_BIN (tests), then distro bwrap: on Ubuntu 24.04+
  # Homebrew bwrap lacks the AppArmor profile.
  if [ -n "${BWRAP_BIN:-}" ] && [ -x "$BWRAP_BIN" ]; then
    :
  elif [ -x /usr/bin/bwrap ]; then
    BWRAP_BIN=/usr/bin/bwrap
  elif BWRAP_BIN=$(command -v bwrap 2>/dev/null) && [ -n "$BWRAP_BIN" ]; then
    :
  elif [ -x /home/linuxbrew/.linuxbrew/bin/bwrap ]; then
    BWRAP_BIN=/home/linuxbrew/.linuxbrew/bin/bwrap
  else
    echo "Error: bubblewrap (bwrap) not found." >&2
    exit 1
  fi
  [ -x "$BWRAP_BIN" ] || { echo "Error: bubblewrap (bwrap) not found." >&2; exit 1; }
}

box_runtime_bind() {
  RUNTIME_BIND=()
  if [ -n "${XDG_RUNTIME_DIR:-}" ] && [ -d "$XDG_RUNTIME_DIR" ]; then
    RUNTIME_BIND=(--bind "$XDG_RUNTIME_DIR" "$XDG_RUNTIME_DIR")
  elif [ -d "/run/user/$(id -u)" ]; then
    RUNTIME_BIND=(--bind "/run/user/$(id -u)" "/run/user/$(id -u)")
  fi
}

box_sync_entries() {
  local flag="$1" src_root="$2" dst_root="$3"
  shift 3
  local src
  for src in "$@"; do
    if [ -d "$src_root/$src" ]; then
      mkdir -p "$dst_root/$src"
      cp "-r${flag}" "$src_root/$src"/. "$dst_root/$src/" 2>/dev/null || true
    fi
  done
}

box_dispatch() {
  local label="$1" status_fn="$2" init_fn="$3" example="$4"
  shift 4
  local sub="${1:-}"
  case "$sub" in
    add | new | create)
      box_validate_name add "${2:-}"
      local box_name="$2" profile_dir="$CONTAINERS_DIR/$2"
      if [ -d "$profile_dir" ]; then
        echo "Box '$box_name' already exists ($profile_dir)."
        exit 0
      fi
      "$init_fn" "$profile_dir" n
      echo "Created $label box '$box_name' in $profile_dir"
      echo "Launch with: $CMD $box_name"
      exit 0
      ;;
    list | ls | --list | -l)
      mkdir -p "$CONTAINERS_DIR"
      echo "$label Boxes in $CONTAINERS_DIR:"
      echo ""
      local boxes=("$CONTAINERS_DIR"/*)
      if [ ! -e "${boxes[0]}" ]; then
        echo "  (No boxes created yet. Create one with: $CMD add <name>)"
        exit 0
      fi
      printf "  %-20s %-18s %s\n" "BOX NAME" "STATUS" "STORAGE LOCATION"
      printf "  %-20s %-18s %s\n" "--------" "------" "----------------"
      local dir
      for dir in "$CONTAINERS_DIR"/*; do
        [ -d "$dir" ] || continue
        printf "  %-20s %-18s %s\n" "$(basename "$dir")" "$("$status_fn" "$dir")" "$dir"
      done
      echo ""
      echo "Usage:"
      echo "  $CMD add <box-name>     Create a new box"
      echo "  $CMD <box-name> [args]  Launch an existing box"
      exit 0
      ;;
    rm | delete | remove)
      box_validate_name rm "${2:-}"
      local target="$CONTAINERS_DIR/$2"
      if [ -d "$target" ]; then
        rm -rf "$target"
        echo "Removed box '$2' ($target)"
      else
        echo "Box '$2' does not exist." >&2
      fi
      exit 0
      ;;
    "" | -h | --help | help)
      cat <<HELP
Usage:
  $CMD add <box-name>         Create a new box profile
  $CMD <box-name> [options]   Launch an existing box
  $CMD list                   List all active boxes
  $CMD rm <box-name>          Delete a box profile

Examples:
  $CMD add $example
  $CMD $example
  $CMD list
HELP
      exit 0
      ;;
  esac
}

box_require_profile() {
  ACCOUNT="$1"
  PROFILE_DIR="$CONTAINERS_DIR/$ACCOUNT"
  if [ ! -d "$PROFILE_DIR" ]; then
    echo "Error: Box '$ACCOUNT' does not exist." >&2
    echo "To create this box, run: $CMD add $ACCOUNT" >&2
    exit 1
  fi
}
