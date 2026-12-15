#!/bin/sh
# Build into the destination directory so replacing an old executable or symlink is atomic.
set -eu

usage='usage: ./install.sh [--skills [--target NAME]...]'
case "${1:-}" in
  --help|-h) echo "$usage"; exit 0 ;;
  --skills) skills=yes; shift ;;
  "") skills=no ;;
  *) echo "$usage" >&2; exit 1 ;;
esac

repo=$(cd "$(dirname "$0")" && pwd -P)
bin_dir=${THREAD_BIN_DIR:-"$HOME/.local/bin"}
config_dir=${XDG_CONFIG_HOME:-"$HOME/.config"}/thread

mkdir -p "$bin_dir" "$config_dir"
if [ -d "$config_dir/skills-dir" ]; then
  echo "expected a file at $config_dir/skills-dir" >&2
  exit 1
fi
bin_dir=$(cd "$bin_dir" && pwd)
source_tmp=
tmp=$(mktemp "$bin_dir/.thread.XXXXXX")
trap 'rm -f "$tmp" "$source_tmp"' EXIT
(cd "$repo" && CGO_ENABLED=0 go build -trimpath -o "$tmp" .)
chmod 755 "$tmp"

# Remember the checkout even when no agent links have been requested yet.
source_tmp=$(mktemp "$config_dir/.skills-dir.XXXXXX")
printf '%s\n' "$repo/skills" > "$source_tmp"
mv -f "$source_tmp" "$config_dir/skills-dir"
mv -f "$tmp" "$bin_dir/thread"

echo "installed $bin_dir/thread"
case ":$PATH:" in
  *":$bin_dir:"*) ;;
  *) echo "warning: $bin_dir is not on PATH" >&2 ;;
esac

if [ "$skills" = yes ]; then
  "$bin_dir/thread" skills install "$@"
else
  echo "Run 'thread skills list' to check agent links or 'thread skills install' to create them."
fi
