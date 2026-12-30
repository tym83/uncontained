#!/usr/bin/env bash
# Build the project's web pages into a directory of static files.
#
#   web/build.sh <output directory> [console|lab]
#
# lab/      exercises; the control plane is in the page
# console/  the page that uncontained-gateway serves next to a control plane
# shared/   the programs and scripts of both
#
# With "console" or "lab" only that page is built. The agent is
# cmd/uncontained-agent, as released, for js/wasm. TINYGO names the tinygo to
# build the example with; by default tools/tinygo.sh gets one.
set -euo pipefail

out=${1:?name the output directory}
only=${2:-all}
root=$(cd "$(dirname "$0")/.." && pwd)
version=${VERSION:-$(git -C "$root" describe --tags --always --dirty 2>/dev/null || echo dev)}
mkdir -p "$out/shared"
out=$(cd "$out" && pwd)
cd "$root"

wasm() { # name, package, go build flags...
  local name=$1 package=$2
  shift 2
  GOOS=js GOARCH=wasm CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X github.com/tym83/uncontained/pkg/agent.Version=$version" \
    "$@" -o "$out/shared/$name.wasm" "$package"
}

cp web/shared/* "$out/shared/"
install -m 0644 "$(go env GOROOT)/lib/wasm/wasm_exec.js" "$out/shared/wasm_exec.js"
wasm agent ./cmd/uncontained-agent
if [ "$only" != lab ]; then
  cp -R web/console "$out/"
  mkdir -p "$out/console/examples"
  cp examples/hello.yaml examples/wasm/primes.yaml "$out/console/examples/"
  wasm console ./cmd/uncontained-lab -tags console
fi
if [ "$only" != console ]; then
  cp -R web/lab "$out/"
  wasm lab ./cmd/uncontained-lab
fi
# Small enough for a ConfigMap, which holds at most 1 MiB.
(cd examples/wasm/primes && "${TINYGO:-$("$root/tools/tinygo.sh")}" build -target=wasip1 -opt=z -no-debug -panic=trap -scheduler=none -o "$out/shared/primes.wasm" .)
for f in "$out"/shared/*.wasm; do gzip -9 -n -k -f "$f"; done
