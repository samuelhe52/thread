#!/bin/sh
# Symlink thread onto PATH.
set -eu

repo=$(cd "$(dirname "$0")" && pwd)
bin_dir=${THREAD_BIN_DIR:-"$HOME/.local/bin"}

mkdir -p "$bin_dir"
chmod +x "$repo/thread.py"
ln -sfn "$repo/thread.py" "$bin_dir/thread"

echo "linked $bin_dir/thread"
case ":$PATH:" in
  *":$bin_dir:"*) ;;
  *) echo "warning: $bin_dir is not on PATH" >&2 ;;
esac
