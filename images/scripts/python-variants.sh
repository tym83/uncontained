#!/usr/bin/env bash
# Lay out py-hello variants that use an interpreter someone else built:
# python-build-standalone for darwin/arm64 and windows/amd64, the official
# python:3.13-slim image as the base of the Linux variants, and the CPython
# WASI build for wasip1/wasm. The app layer (app/server.py) is the same
# directory in every variant, so its digest is shared.
#
#   python-variants.sh OUTROOT
set -euo pipefail
outroot=$1
here=$(cd "$(dirname "$0")/.." && pwd)
PBS_TAG=${PBS_TAG:-20261201}
PBS_PY=${PBS_PY:-3.13.18}
WASI_TAG=${WASI_TAG:-v3.13.17}
WASI_ASSET=${WASI_ASSET:-python-3.13.17-wasi_sdk-24.zip}
img=py-hello
labels='{"org.opencontainers.image.source":"https://github.com/tym83/uncontained","dev.uncontained.runtime":"python"}'

result() { echo "{\"image\":\"$img\",\"platform\":\"$1\",\"ok\":$2,\"seconds\":$3${4:+,\"error\":$4}}" >>"$outroot/results-$img.jsonl"; }
now() { date +%s.%N; }

app() { mkdir -p "$1/app/app" && cp "$here/python-hello/app/server.py" "$1/app/app/"; }

pbs() { # platform triple entry...
	local plat=$1 triple=$2 out=$outroot/$img/${1/\//-} t0
	t0=$(now)
	mkdir -p "$out/python"
	curl -fsSL "https://github.com/astral-sh/python-build-standalone/releases/download/$PBS_TAG/cpython-$PBS_PY+$PBS_TAG-$triple-install_only_stripped.tar.gz" | tar -xz -C "$out/python"
	app "$out"
	echo "$out"
	secs=$(awk -v a="$(now)" -v b="$t0" 'BEGIN{printf "%.2f", a-b}')
	result "$plat" true "$secs"
	echo "$secs" >"$out/.secs"
}

# darwin/arm64: relocatable interpreter under /python.
out=$(pbs darwin/arm64 aarch64-apple-darwin | tail -1)
cat >"$out/variant.json" <<JSON
{"os":"darwin","arch":"arm64","layers":["python","app"],"workingDir":"/",
 "entrypoint":["/python/bin/python3","app/server.py"],"exposedPorts":["8080/tcp"],
 "labels":$labels,"buildSeconds":$(cat "$out/.secs")}
JSON
rm "$out/.secs"

# windows/amd64: same, on nanoserver so it also runs as a Windows container.
out=$(pbs windows/amd64 x86_64-pc-windows-msvc | tail -1)
cat >"$out/variant.json" <<JSON
{"os":"windows","arch":"amd64","base":"mcr.microsoft.com/windows/nanoserver:ltsc2022",
 "layers":["python","app"],"workingDir":"C:\\\\",
 "entrypoint":["C:\\\\python\\\\python.exe","app/server.py"],"exposedPorts":["8080/tcp"],
 "labels":$labels,"buildSeconds":$(cat "$out/.secs")}
JSON
rm "$out/.secs"

# linux: the official slim image is the interpreter layer set.
for arch in amd64 arm64; do
	out=$outroot/$img/linux-$arch
	app "$out"
	cat >"$out/variant.json" <<JSON
{"os":"linux","arch":"$arch","base":"docker.io/library/python:3.13-slim",
 "layers":["app"],"workingDir":"/","entrypoint":["python3","app/server.py"],"exposedPorts":["8080/tcp"],
 "labels":$labels,"buildSeconds":0}
JSON
	result "linux/$arch" true 0
done

# wasip1/wasm: CPython's WASI build; the rootfs is pre-opened as "/".
t0=$(now)
out=$outroot/$img/wasip1-wasm
mkdir -p "$out/python/python"
curl -fsSL -o /tmp/py-wasi.zip "https://github.com/brettcannon/cpython-wasi-build/releases/download/$WASI_TAG/$WASI_ASSET"
unzip -q /tmp/py-wasi.zip -d "$out/python/python"
rm /tmp/py-wasi.zip
app "$out"
wasm=$(cd "$out/python" && find . -name 'python*.wasm' | head -1 | sed 's#^\.##')
secs=$(awk -v a="$(now)" -v b="$t0" 'BEGIN{printf "%.2f", a-b}')
cat >"$out/variant.json" <<JSON
{"os":"wasip1","arch":"wasm","layers":["python","app"],"workingDir":"/",
 "entrypoint":["$wasm","/app/server.py"],
 "labels":$labels,"buildSeconds":$secs}
JSON
result wasip1/wasm true "$secs"
echo "wasip1 entry: $wasm"; ls "$out/python/python" | head
