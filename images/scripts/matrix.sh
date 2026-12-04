#!/bin/sh
# The portability check for one host: run each image of the matrix with
# `unc image run` and check that it does real work (a page is fetched, Redis
# answers PING and keeps a key, a script prints its result).
#
#   matrix.sh UNC TAG HOSTNAME   (TAG: sha-<commit> of the images and conversions)
#
# Appends one JSON line per image to ${RESULTS:-matrix.jsonl}.
set -u
unc=$1 tag=$2 host=$3
results=${RESULTS:-matrix.jsonl}
G=ghcr.io/tym83
# each image is unpacked here and removed after its check, so that small
# VM disks do not fill up
work=$(mktemp -d)
row() { # image ok variant detail
	d=$(printf '%s' "$4" | tr '\n\r"' '  '"'"'' | cut -c1-300)
	echo "{\"image\":\"$1\",\"host\":\"$host\",\"ok\":$2,\"variant\":\"$3\",\"detail\":\"$d\"}" >>"$results"
	echo "== $1 on $host: ok=$2 ($3) $d"
}
variant() { # the runtime label of the variant unc picked, from its log
	grep -o 'runtime=[a-z-]*' "$1" | head -1 | cut -d= -f2
}
server() { # image ref port probe-kind probe-target expect [args...]
	name=$1 ref=$2 port=$3 kind=$4 target=$5 expect=$6
	shift 6
	log=$(mktemp)
	PORT=$port "$unc" image run --timeout 120s --rootfs "$work/$name" "$ref" -- "$@" >"$log" 2>&1 &
	pid=$!
	if [ "$kind" = http ]; then
		out=$("$unc" probe http "$target" --expect "$expect" --timeout 90s 2>&1) && ok=true || ok=false
	else
		out=$("$unc" probe redis "$target" --timeout 90s 2>&1) && ok=true || ok=false
	fi
	kill $pid 2>/dev/null
	wait $pid 2>/dev/null
	[ $ok = true ] || out="$out | $(grep -v '^unc: exec' "$log" | tail -3)"
	row "$name" $ok "$(variant "$log")" "$out"
	rm -rf "$log" "$work/$name"
}
script() { # image ref expect [args...]
	name=$1 ref=$2 expect=$3
	shift 3
	log=$(mktemp)
	out=$("$unc" image run --timeout 120s --rootfs "$work/$name" "$ref" -- "$@" 2>"$log") && ok=true || ok=false
	echo "$out" | grep -q "$expect" || ok=false
	[ $ok = true ] || out="$out | $(grep -v '^unc: exec' "$log" | tail -3)"
	row "$name" $ok "$(variant "$log")" "$(echo "$out" | head -3)"
	rm -rf "$log" "$work/$name"
}
# the network of a fresh emulator or VM may need a moment: wait until the
# registry resolves and answers
for i in 1 2 3 4 5 6 7 8 9 10 11 12; do
	"$unc" image run --timeout 20s --rootfs "$work/warm" $G/unc-hello:$tag -- -once >/dev/null 2>&1 && break
	sleep 5
done
server unc-hello $G/unc-hello:$tag 18080 http http://127.0.0.1:18080/ unc-hello
server caddy $G/unc-caddy:$tag 18081 http http://127.0.0.1:18081/ caddy
server py-hello $G/unc-py-hello:$tag 18082 http http://127.0.0.1:18082/ py-hello
server redis $G/unc-conv-redis:$tag 16379 redis 127.0.0.1:16379 "" --port 16379 --bind 0.0.0.0 --save "" --protected-mode no
server nginx $G/unc-conv-nginx:$tag 80 http http://127.0.0.1:80/ "Welcome to nginx" -g 'daemon off; master_process off;'
script python $G/unc-conv-python:$tag 42 -c 'print(6*7)'
script node $G/unc-conv-node:$tag 42 -e 'console.log(6*7)'
script busybox $G/unc-conv-busybox:$tag 42 -c 'echo $((6*7))'
