#!/usr/bin/env bash
# Print the path of a pinned tinygo, and download it the first time.
set -euo pipefail

version=0.45.0
case $(uname -m) in
  x86_64) arch=amd64 sum=a8557e525b8b125b02ca52b6ece5ec3bd9bda8e6d9a04321a3b3a9c5c82bc8a8 ;;
  *) echo "tinygo.sh: set TINYGO; there is no pinned tinygo for $(uname -m)" >&2; exit 1 ;;
esac
dir=${XDG_CACHE_HOME:-$HOME/.cache}/uncontained/tinygo-$version
if [ ! -x "$dir/tinygo/bin/tinygo" ]; then
  part=$(mktemp -d)
  trap 'rm -rf "$part"' EXIT
  file=tinygo$version.linux-$arch.tar.gz
  curl -fsSL -o "$part/$file" "https://github.com/tinygo-org/tinygo/releases/download/v$version/$file"
  echo "$sum  $part/$file" | sha256sum -c - >&2
  mkdir -p "$dir"
  tar -C "$dir" -xzf "$part/$file"
fi
echo "$dir/tinygo/bin/tinygo"
