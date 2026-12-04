#!/usr/bin/env bash
# Build one Go program for one platform and lay it out as an image variant.
#
#   go-variant.sh IMAGE GOOS/GOARCH OUTROOT SRCDIR PKG BIN [CONFDIR]
#
# Writes OUTROOT/IMAGE/<os>-<arch>/{variant.json,bin/,conf/} on success and
# appends one JSON line (ok, seconds, size, error tail) to
# OUTROOT/results-IMAGE-OS-ARCH.jsonl either way. Every target gets its own empty
# GOCACHE so the time is a cold build. ENTRY_ARGS (a JSON array) is appended
# to the entrypoint.
set -uo pipefail
image=$1 target=$2 src=$4 pkg=$5 binname=$6 conf=${7:-}
outroot=$(mkdir -p "$3" && cd "$3" && pwd)
[ -n "$conf" ] && conf=$(cd "$conf" && pwd)
os=${target%/*} arch=${target#*/}
out=$outroot/$image/$os-$arch
mkdir -p "$out/bin"
ext=""
case $os in windows) ext=.exe ;; wasip1) ext=.wasm ;; esac
bin=$binname$ext
cache=$(mktemp -d)
log=$outroot/log-$image-$os-$arch.txt
start=$(date +%s.%N)
(cd "$src" && CGO_ENABLED=0 GOOS=$os GOARCH=$arch GOCACHE=$cache \
	go build -trimpath -ldflags "-s -w -X main.version=${VERSION:-dev}" -o "$out/bin/$bin" "$pkg") >"$log" 2>&1
rc=$?
end=$(date +%s.%N)
secs=$(awk -v a="$end" -v b="$start" 'BEGIN{printf "%.2f", a-b}')
rm -rf "$cache"
if [ $rc -ne 0 ]; then
	err=$(tail -n 15 "$log" | jq -Rs .)
	echo "{\"image\":\"$image\",\"platform\":\"$target\",\"ok\":false,\"seconds\":$secs,\"error\":$err}" >>"$outroot/results-$image-$os-$arch.jsonl"
	rm -rf "$out"
	echo "::warning::$image $target failed to build"
	exit 0
fi
size=$(stat -c %s "$out/bin/$bin")
echo "{\"image\":\"$image\",\"platform\":\"$target\",\"ok\":true,\"seconds\":$secs,\"size\":$size}" >>"$outroot/results-$image-$os-$arch.jsonl"

layers='["bin"]'
if [ -n "$conf" ]; then
	mkdir -p "$out/conf" && cp -R "$conf"/. "$out/conf/"
	layers='["conf","bin"]'
fi
if [ "$os" = windows ]; then
	entry=$(jq -nc --arg b "C:\\$bin" --argjson a "${ENTRY_ARGS:-[]}" '[$b] + $a')
	base='"base":"mcr.microsoft.com/windows/nanoserver:ltsc2022","workingDir":"C:\\",'
else
	entry=$(jq -nc --arg b "/$bin" --argjson a "${ENTRY_ARGS:-[]}" '[$b] + $a')
	base='"workingDir":"/",'
fi
cat >"$out/variant.json" <<JSON
{"os":"$os","arch":"$arch",$base
 "layers":$layers,"entrypoint":$entry,"exposedPorts":["8080/tcp"],
 "labels":{"org.opencontainers.image.source":"https://github.com/tym83/uncontained","dev.uncontained.runtime":"native"},
 "buildSeconds":$secs}
JSON
echo "$image $target ok in ${secs}s ($size bytes)"
