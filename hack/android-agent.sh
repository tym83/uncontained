#!/usr/bin/env bash
# Build the agent as a cgo executable for Android (so that it resolves
# names through bionic, as Android has no /etc/resolv.conf) and put it into
# the app as libuncontained_agent.so for arm64-v8a and x86_64.
set -euo pipefail
NDK=${ANDROID_NDK_LATEST_HOME:-${ANDROID_NDK_HOME:?NDK}}
TC=$NDK/toolchains/llvm/prebuilt/linux-x86_64/bin
VERSION=${VERSION:-$(git describe --tags --always 2>/dev/null || echo dev)}
for pair in arm64:arm64-v8a:aarch64 amd64:x86_64:x86_64; do
  IFS=: read -r goarch abi triple <<<"$pair"
  out=apps/android/app/src/main/jniLibs/$abi
  mkdir -p "$out"
  CGO_ENABLED=1 GOOS=android GOARCH=$goarch CC=$TC/${triple}-linux-android26-clang \
    go build -trimpath -ldflags "-s -w -X github.com/tym83/uncontained/pkg/agent.Version=$VERSION" \
    -o "$out/libuncontained_agent.so" ./cmd/uncontained-agent
  file "$out/libuncontained_agent.so"
done
