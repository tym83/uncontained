#!/bin/sh
# Package the system's own CPython (FreeBSD pkg, OmniOS IPS) as a py-hello
# variant: the interpreter, its standard library and every shared library
# ldd reports, at their usual paths. LD_LIBRARY_PATH and PYTHONHOME use
# ${UNC_ROOTFS} (the rootfs path on the host, empty inside a chroot or jail).
#
#   python-native-pack.sh OUTROOT OS ARCH PYTHON PREFIX
set -eu
outroot=$1 os=$2 arch=$3 py=$4 prefix=$5
here=$(cd "$(dirname "$0")/.." && pwd)
out=$outroot/py-hello/$os-$arch
t0=$(date +%s)
mkdir -p "$out/python" "$out/app/app"
cp "$here/python-hello/app/server.py" "$out/app/app/"
real=$(python3 -c 'import os,sys;print(os.path.realpath(sys.argv[1]))' "$py" 2>/dev/null || echo "$py")
ver=$("$py" -c 'import sys;print("%d.%d"%sys.version_info[:2])')
stdlib=$("$py" -c 'import sysconfig;print(sysconfig.get_paths()["stdlib"])')
dynload=$("$py" -c 'import sysconfig;print(sysconfig.get_paths()["platstdlib"])')/lib-dynload
copy() { mkdir -p "$out/python$(dirname "$1")"; cp -pR "$1" "$out/python$1"; }
copy "$real"
mkdir -p "$out/python$prefix/bin"
ln -sf "$real" "$out/python$prefix/bin/python3"
(cd / && ${TAR:-tar} -cf - --exclude test --exclude __pycache__ --exclude idlelib --exclude tkinter ".${stdlib}") | (cd "$out/python" && tar -xf -)
# "lib => /path" (FreeBSD, NetBSD, illumos) or a table ending in the path (OpenBSD)
libs=$( { ldd "$real"; for so in "$dynload"/*.so; do ldd "$so" 2>/dev/null; done; } |
	awk '/=>/ {print $3; next} $NF ~ /^\/.*\.so[.0-9]*$/ {print $NF}' | grep '^/' | grep -v "^$real\$" | sort -u)
for l in $libs; do copy "$l"; done
# the runtime linker itself, for a chroot or jail
for l in /libexec/ld-elf.so.1 /usr/lib/ld.so.1 /lib/ld.so.1 /usr/libexec/ld.so /libexec/ld.elf_so /usr/libexec/ld.elf_so; do [ -e "$l" ] && copy "$l"; done
secs=$(( $(date +%s) - t0 ))
libdirs=$(echo "$libs" | xargs -n1 dirname | sort -u | sed 's#^#${UNC_ROOTFS}#' | paste -sd: -)
cat >"$out/variant.json" <<JSON
{"os":"$os","arch":"$arch","layers":["python","app"],"workingDir":"/",
 "entrypoint":["$real","app/server.py"],
 "env":["LD_LIBRARY_PATH=$libdirs","PYTHONHOME=\${UNC_ROOTFS}$prefix"],
 "exposedPorts":["8080/tcp"],
 "labels":{"org.opencontainers.image.source":"https://github.com/tym83/uncontained","dev.uncontained.runtime":"python"},
 "buildSeconds":$secs}
JSON
echo "{\"image\":\"py-hello\",\"platform\":\"$os/$arch\",\"ok\":true,\"seconds\":$secs,\"python\":\"$ver\"}" >>"$outroot/results-py-hello-$os.jsonl"
du -sh "$out/python"
cat "$out/variant.json"
