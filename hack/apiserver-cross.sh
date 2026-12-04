#!/usr/bin/env bash
# Try to build uncontained-apiserver for every OS, with the patched
# dependencies of hack/ports.sh; print a Markdown table
# with the first error lines for the targets that do not build.
set -u
# Dependencies patched for the systems upstream does not build for (ports/).
hack/ports.sh prepare >/dev/null
export GOWORK=$PWD/.ports/go.work
echo "| target | result | first errors |"
echo "|---|---|---|"
for t in linux/amd64 linux/arm64 windows/amd64 darwin/arm64 freebsd/amd64 openbsd/amd64 netbsd/amd64 illumos/amd64 plan9/amd64 android/arm64 js/wasm; do
  os=${t%/*}; arch=${t#*/}
  if err=$(CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -o /dev/null ./cmd/uncontained-apiserver 2>&1); then
    echo "| $t | builds | |"
  else
    first=$(echo "$err" | grep -v '^#' | head -4 | sed 's/|/\\|/g' | sed "s#$PWD/##g; s#$(go env GOMODCACHE)/##g" | tr '\n' ' ')
    echo "| $t | fails | \`$first\` |"
  fi
done
