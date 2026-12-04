#!/bin/sh
# Overhead of the three ways an image runs on a non-Linux machine, measured
# with one workload: the native variant of unc-hello, its linux/amd64
# variant under blink, and its wasip1 variant in wazero (through unc, as the
# agent runs it). Runs on a stand machine with /var/uncontained/unc.
#
#   img-overhead.sh TAG [N]      N: primes below N for the CPU loop (3000000)
#
# Prints one JSON line per mode: start-up (the mean of ten `-once` runs;
# for wasm the median of five), the CPU loop (the program's own timer)
# and the peak resident memory during the loop.
set -eu
tag=$1 n=${2:-3000000}
G=ghcr.io/tym83 unc=${UNC:-/var/uncontained/unc} w=/var/tmp/unc-overhead
os=$(uname -s | tr 'A-Z' 'a-z'); [ "$os" = sunos ] && os=illumos
mkdir -p $w

# fetch the three variants of unc-hello, and blink from a converted image
[ -x $w/native/unc-hello ] || $unc image run --rootfs $w/native $G/unc-hello:$tag -- -once >/dev/null 2>&1
[ -x $w/wasm/unc-hello ] || [ -f $w/wasm/unc-hello.wasm ] || $unc image run --platform wasip1/wasm --rootfs $w/wasm $G/unc-hello:$tag -- -once >/dev/null 2>&1 || true
blink="" flags=""
if [ "$os" != linux ]; then
	[ -x $w/linux/unc-hello ] || $unc image run --platform linux/amd64 --rootfs $w/linux $G/unc-hello:$tag -- -once >/dev/null 2>&1 || true
	[ -x $w/conv/blink/blink ] || $unc image run --rootfs $w/conv $G/unc-conv-busybox:$tag -- true >/dev/null 2>&1 || true
	blink=$w/conv/blink/blink
	# the flags the convert job records for this OS (blink-<os>-amd64.flags)
	case $os in openbsd) flags="-m -j" ;; illumos) flags="-m" ;; esac
fi

# measure CMD...: prints "seconds kib" (kib 0 when the OS does not say)
measure() {
	case $os in
	linux) /usr/bin/time -f '%e %M' "$@" 2>&1 >/dev/null | tail -1 ;;
	freebsd | openbsd | netbsd | darwin)
		/usr/bin/time -l "$@" 2>&1 >/dev/null | awk '/ real /{s=$1} /maximum resident set size/{k=$1} END{
			if (k > 1000000) k = int(k/1024)  # bytes on macOS
			print s, k+0}' ;;
	illumos)
		# no peak RSS from time(1): sample ps while the program runs
		t0=$(perl -MTime::HiRes=time -e 'printf "%.3f", time')
		"$@" >/dev/null 2>&1 & pid=$!
		max=0
		while kill -0 $pid 2>/dev/null; do
			r=$(ps -o rss= -p $pid 2>/dev/null | tr -d ' ') || r=0
			[ -n "$r" ] && [ "$r" -gt "$max" ] && max=$r
			sleep 0.05
		done
		wait $pid || true
		t1=$(perl -MTime::HiRes=time -e 'printf "%.3f", time')
		echo "$t1 $t0 $max" | awk '{printf "%.3f %d\n", $1-$2, $3}' ;;
	esac
}
median() { sort -n | awk '{a[NR]=$1} END{print a[int((NR+1)/2)]}'; }

run() { # mode cmd...
	mode=$1; shift
	# ten starts in a row as one measurement: a single start is below the
	# resolution of time(1)
	t=$(measure sh -c 'i=0; while [ $i -lt 10 ]; do "$@" -once >/dev/null 2>&1; i=$((i+1)); done' _ "$@" | cut -d' ' -f1)
	start=$(echo "$t" | awk '{printf "%.4f", $1/10}')
	out=$("$@" -bench $n 2>/dev/null | grep '^bench' || echo "bench failed")
	cpu=$(echo "$out" | sed -n 's/.* in \([0-9.]*\) s.*/\1/p')
	rss=$(measure "$@" -bench $n | cut -d' ' -f2)
	emit
}
emit() {
	printf '{"os":"%s","mode":"%s","startSeconds":%s,"cpuSeconds":%s,"maxRSSKiB":%s,"out":"%s"}\n' \
		"$os" "$mode" "${start:-null}" "${cpu:-null}" "${rss:-null}" "$out"
}

run native $w/native/unc-hello
[ -n "$blink" ] && [ -x "$blink" ] && run blink $blink $flags $w/linux/unc-hello

# wasm through unc (wazero, compiled where it can be), as the agent runs it.
# unc pulls the image on every run, so start-up is unc's own run time
# (compiling the module and running it) and memory is unc's peak, which
# includes the compiler.
mode=wasm
wasm() { $unc image run --platform wasip1/wasm --rootfs $w/wasm --report $w/report.jsonl $G/unc-hello:$tag -- "$@"; }
rm -f $w/report.jsonl
for i in 1 2 3 4 5; do wasm -once >/dev/null 2>&1 || true; done
start=$(sed -n 's/.*"runSeconds":\([0-9.e-]*\).*/\1/p' $w/report.jsonl | median)
rm -f $w/report.jsonl
out=$(wasm -bench $n 2>/dev/null | grep '^bench' || echo "bench failed")
cpu=$(echo "$out" | sed -n 's/.* in \([0-9.]*\) s.*/\1/p')
rss=$(measure $unc image run --platform wasip1/wasm --rootfs $w/wasm $G/unc-hello:$tag -- -bench $n | cut -d' ' -f2)
emit
