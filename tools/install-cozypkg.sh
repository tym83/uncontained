#!/usr/bin/env bash
# Put the released cozypkg into a directory: tools/install-cozypkg.sh <directory>
set -euo pipefail

version=v1.8.1
bin=${1:?name the directory for the binary}
mkdir -p "$bin"
part=$(mktemp -d)
trap 'rm -rf "$part"' EXIT
base=https://github.com/cozystack/cozystack/releases/download/$version
file=cozypkg-linux-$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/').tar.gz
curl -fsSL -o "$part/$file" "$base/$file"
curl -fsSL -o "$part/sums" "$base/cozypkg-checksums.txt"
(cd "$part" && grep " $file\$" sums | sha256sum -c - >&2)
tar -xzf "$part/$file" -C "$bin" cozypkg
"$bin/cozypkg" validate --help > /dev/null
