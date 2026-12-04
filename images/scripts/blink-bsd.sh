#!/bin/sh
# Build blink on a BSD with epoll on top of kqueue: blink passes a Linux
# program's epoll calls to the host, and without them Redis, nginx and other
# event-loop servers stop at "Failed creating the event loop". epoll-shim
# (https://github.com/jiixyj/epoll-shim) is built as a static, position
# independent library and linked into blink, so the binary has no new
# runtime dependency. Its interposing part wraps close(2) and friends, so
# a closed descriptor leaves the epoll set as it does on Linux (otherwise
# nginx's next connection on the same number fails with EEXIST).
#
#   blink-bsd.sh BLINK_SRC EPOLL_SHIM_SRC OUT
set -eu
blink=$(cd "$1" && pwd) shim=$(cd "$2" && pwd)
out=$(cd "$(dirname "$3")" && pwd)/$(basename "$3")
prefix=$shim/inst
(cd "$shim" && cmake -S . -B b -DCMAKE_BUILD_TYPE=Release -DBUILD_SHARED_LIBS=OFF -DBUILD_TESTING=OFF \
	-DCMAKE_POSITION_INDEPENDENT_CODE=ON -DCMAKE_INSTALL_PREFIX="$prefix" >/dev/null &&
	cmake --build b -j2 >/dev/null && cmake --install b >/dev/null)
cd "$blink"
rt=; [ -e /usr/lib/librt.a ] || [ -e /usr/lib/librt.so ] && rt=-lrt
plain() { # blink as upstream builds it, without epoll
	gmake clean >/dev/null 2>&1 || true
	rm -f config.h config.mk
	./configure >configure.log 2>&1 || { tail -20 configure.log; exit 1; }
	gmake -j2 o//blink/blink
}
if CFLAGS="-I$prefix/include/libepoll-shim" LDLIBS="$prefix/lib/libepoll-shim-interpose.a $prefix/lib/libepoll-shim.a $rt" \
	./configure >configure.log 2>&1 && grep -q '^#define HAVE_EPOLL_PWAIT1' config.h && gmake -j2 o//blink/blink; then
	echo "blink: built with epoll-shim"
else
	# without epoll blink still runs programs that do not use it
	echo "blink: epoll-shim build failed, building without it; the epoll check said:"
	grep -A25 'checking for epoll_pwait()' configure.log config.log 2>/dev/null | grep -v '^$' | head -30 || true
	plain
fi
cp o//blink/blink "$out"
