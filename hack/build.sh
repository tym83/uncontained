#!/usr/bin/env bash
# Build the binaries into OUT (default out/) with versions stamped:
# the Kubernetes version the apiserver reports and the agent's version.
#   GOOS=... GOARCH=... hack/build.sh [OUT] [packages...]
set -euo pipefail
cd "$(dirname "$0")/.."
OUT=${1:-out}; shift || true
PKGS=${*:-./cmd/...}
KUBE=$(go list -m -f '{{.Version}}' k8s.io/kubernetes)
VERSION=${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}
LD="-X k8s.io/component-base/version.gitVersion=$KUBE -X k8s.io/component-base/version.gitMajor=$(echo $KUBE | cut -d. -f1 | tr -d v) -X k8s.io/component-base/version.gitMinor=$(echo $KUBE | cut -d. -f2) -X k8s.io/component-base/version.gitTreeState=clean -X k8s.io/component-base/version.buildDate=$(date -u +%Y-%m-%dT%H:%M:%SZ) -X github.com/tym83/uncontained/pkg/agent.Version=$VERSION"
mkdir -p "$OUT"
go build -trimpath -ldflags "$LD" -o "$OUT/" $PKGS
