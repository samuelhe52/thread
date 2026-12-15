#!/bin/sh
# Build into the destination directory so replacing an old executable or symlink is atomic.
set -eu

repo=$(cd "$(dirname "$0")" && pwd)
bin_dir=${THREAD_BIN_DIR:-"$HOME/.local/bin"}

mkdir -p "$bin_dir"
bin_dir=$(cd "$bin_dir" && pwd)
tmp=$(mktemp "$bin_dir/.thread.XXXXXX")
trap 'rm -f "$tmp"' EXIT
(cd "$repo" && CGO_ENABLED=0 go build -trimpath -o "$tmp" .)
chmod 755 "$tmp"
mv -f "$tmp" "$bin_dir/thread"

echo "installed $bin_dir/thread"
case ":$PATH:" in
  *":$bin_dir:"*) ;;
  *) echo "warning: $bin_dir is not on PATH" >&2 ;;
esac
