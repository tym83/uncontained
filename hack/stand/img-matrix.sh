#!/bin/sh
# The portability matrix on the stand: one Program per image, run by the
# agent of every stand machine (label uncontained.dev/stand=img), each
# checked for real work from the control-plane VM. Runs there as root.
#   img-matrix.sh TAG IPS-FILE [image...]    IPS-FILE: lines "<machine> <ip>"
# Appends JSON lines to ${RESULTS:-/root/matrix-stand.jsonl}.
set -u
TAG=$1 IPS=$2
shift 2
export KUBECONFIG=/var/lib/unc/pki/admin.kubeconfig
UNC=/root/out/files/unc-linux-amd64
KU=/root/out/kubectl-uncontained
RESULTS=${RESULTS:-/root/matrix-stand.jsonl}
G=ghcr.io/tym83
PLATS='[linux/amd64, freebsd/amd64, openbsd/amd64, netbsd/amd64, illumos/amd64, plan9/amd64, wasip1/wasm]'

program() { # name image extra-yaml
  cat <<YAML | kubectl apply -f - >/dev/null
apiVersion: uncontained.dev/v1alpha1
kind: Program
metadata: {name: m-$1}
spec:
  selector: {matchLabels: {uncontained.dev/stand: img}}
  image: $2
  platforms: $PLATS
  restartPolicy: Never
$3
YAML
}
row() { # image machine ok detail
  plat=$(kubectl get run m-$1-$2 -o jsonpath='{.spec.platform}' 2>/dev/null)
  d=$(printf '%s' "$4" | tr '\n\r"' '  '"'"'' | cut -c1-300)
  echo "{\"image\":\"$1\",\"host\":\"$2\",\"platform\":\"$plat\",\"ok\":$3,\"detail\":\"$d\"}" >>"$RESULTS"
  echo "== $1 on $2 ($plat): ok=$3 $d"
}
failure() { # why a Run did not do its work: its phase, message and last output
  kubectl get run m-$1-$2 -o jsonpath='{.status.phase} {.status.message}' 2>/dev/null
  echo " | $($KU output m-$1-$2 2>/dev/null | tail -4)"
}
server() { # image ref port kind expect extra-yaml
  name=$1 ref=$2 port=$3 kind=$4 expect=$5
  program "$name" "$ref" "$6"
  sleep 5
  while read -r m ip; do
    if [ "$kind" = http ]; then
      out=$($UNC probe http "http://$ip:$port/" --expect "$expect" --timeout 150s 2>&1) && ok=true || ok=false
    else
      out=$($UNC probe redis "$ip:$port" --timeout 150s 2>&1) && ok=true || ok=false
    fi
    [ $ok = true ] || out="$out | $(failure $name $m)"
    row "$name" "$m" $ok "$out"
  done <"$IPS"
  kubectl delete program m-$name --wait=false >/dev/null
}
script() { # image ref expect extra-yaml
  name=$1 ref=$2 expect=$3
  program "$name" "$ref" "$4"
  while read -r m ip; do
    i=0
    while [ $i -lt 60 ]; do
      ph=$(kubectl get run m-$name-$m -o jsonpath='{.status.phase}' 2>/dev/null)
      case $ph in Succeeded|Failed) break ;; esac
      sleep 5; i=$((i + 1))
    done
    out=$($KU output m-$name-$m 2>/dev/null | grep -v '^image \|^pulled ' | tail -3)
    ok=false; [ "$ph" = Succeeded ] && echo "$out" | grep -q "$expect" && ok=true
    [ $ok = true ] || out="$out | $(failure $name $m)"
    row "$name" "$m" $ok "$out"
  done <"$IPS"
  kubectl delete program m-$name --wait=false >/dev/null
}

want() { [ $# -eq 0 ] && return 0; for w in $SEL; do [ "$w" = "$1" ] && return 0; done; return 1; }
SEL="$*"
ALL=""; [ -z "$SEL" ] && ALL=1
go() { [ -n "$ALL" ] || want "$1"; }

go unc-hello && server unc-hello $G/unc-hello:$TAG 18080 http unc-hello "  variants: [{env: [{name: PORT, value: '18080'}]}, {os: wasip1, args: [-once]}]"
go caddy && server caddy $G/unc-caddy:$TAG 18081 http caddy "  variants: [{env: [{name: PORT, value: '18081'}]}]"
go py-hello && server py-hello $G/unc-py-hello:$TAG 18082 http py-hello "  variants: [{env: [{name: PORT, value: '18082'}]}]"
go redis && server redis $G/unc-conv-redis:$TAG 16379 redis "" "  variants: [{args: [--port, '16379', --bind, 0.0.0.0, --save, '', --protected-mode, 'no']}]"
# under blink nginx serves in its single-process mode: its workers get no
# events from the listening sockets they inherit (epoll-shim on kqueue)
go nginx && server nginx $G/unc-conv-nginx:$TAG 80 http "Welcome to nginx" "  variants: [{os: linux}, {args: [-g, 'daemon off; master_process off;']}]"
go python && script python $G/unc-conv-python:$TAG 42 "  variants: [{args: [-c, 'print(6*7)']}]"
go node && script node $G/unc-conv-node:$TAG 42 "  variants: [{args: [-e, 'console.log(6*7)']}]"
go busybox && script busybox $G/unc-conv-busybox:$TAG 42 "  variants: [{args: [-c, 'echo \$((6*7))']}]"
