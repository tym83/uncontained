#!/bin/sh
# Pull one image with `unc image run` and check that it answers.
#
#   smoke.sh UNC REF KIND [PLATFORM]
#
# KIND is `once` (the program runs with ${ARGS} (default -once) and must exit
# 0: unc-hello -once, py-hello --once, every wasip1 variant, `version` of a
# converted image) or `http` (a server: started with
# PORT set, probed with curl, stopped by unc's --timeout). Appends a JSON
# line to ${RESULTS:-smoke.jsonl} and a table row to $GITHUB_STEP_SUMMARY
# when it is set. Exits non-zero when the image does not answer.
set -u
unc=$1 ref=$2 kind=$3 plat=${4:-}
results=${RESULTS:-smoke.jsonl}
port=${PORT:-18080}
host=$(uname -sm | tr ' ' /)
log=$(mktemp)
out=$(mktemp)
pf=
[ -n "$plat" ] && pf="--platform=$plat"
t0=$(date +%s)
ok=false
case $kind in
once)
	# shellcheck disable=SC2086
	"$unc" image run $pf --timeout 120s --report "$results.run" "$ref" -- ${ARGS--once} >"$out" 2>"$log" && ok=true
	# a once-program that had to be stopped did not answer
	grep -q 'unc: stopped after' "$log" && ok=false
	;;
http)
	export PORT=$port
	# shellcheck disable=SC2086
	"$unc" image run $pf --timeout 90s --report "$results.run" "$ref" >"$log" 2>&1 &
	pid=$!
	i=0
	while [ $i -lt 80 ]; do
		if curl -fsS "http://127.0.0.1:$port/" >"$out" 2>/dev/null; then ok=true; break; fi
		kill -0 $pid 2>/dev/null || break
		sleep 1
		i=$((i + 1))
	done
	kill $pid 2>/dev/null
	wait $pid 2>/dev/null
	;;
*)
	echo "unknown kind $kind" >&2
	exit 2
	;;
esac
secs=$(($(date +%s) - t0))
[ -s "$out" ] || grep -v '^unc: ' "$log" >"$out"
answer=$(head -c 400 "$out" | tr '\n\r' '  ' | sed 's/"/\\"/g')
tail=$(tail -n 8 "$log" | tr '\n\r' '  ' | sed 's/"/\\"/g')
echo "{\"ref\":\"$ref\",\"platform\":\"${plat:-host}\",\"host\":\"$host\",\"kind\":\"$kind\",\"ok\":$ok,\"seconds\":$secs,\"answer\":\"$answer\",\"log\":\"$tail\"}" >>"$results"
echo "== $ref ${plat:-host} on $host: ok=$ok in ${secs}s"
cat "$out"
echo "-- unc log:"
tail -n 20 "$log"
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
	echo "| \`${ref##*/}\` | ${plat:-host} | $host | $ok | ${secs}s | $(echo "$answer" | cut -c1-120) |" >>"$GITHUB_STEP_SUMMARY"
fi
rm -f "$log" "$out"
[ "$ok" = true ]
