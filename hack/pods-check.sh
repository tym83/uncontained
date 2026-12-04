#!/usr/bin/env bash
# A conformance-like subset of the Pod API, run on every OS that has a node:
# the upstream e2e images (agnhost, busybox) have no FreeBSD or illumos
# builds, so these checks mirror the e2e tests with unc-hello (-once, -env,
# -cat). Prints one line per check and a table.
#
#   OSES="linux freebsd illumos" HELLO=ghcr.io/tym83/unc-hello:<tag> hack/pods-check.sh
#
# Mirrored e2e tests (test/e2e/common/node):
#   run       Pods should run to completion (restartPolicy Never, Succeeded, exit 0)
#   fail      a failing container ends the Pod Failed with its exit code
#   logs      kubectl logs returns the container's output
#   env-cm    ConfigMap should be consumable via environment variable
#   env-sec   Secrets should be consumable from pods in env vars
#   env-dw    Downward API should provide pod name, namespace and IP as env vars
#   expand    Variable Expansion should allow composing env vars into new env vars
#   vol-cm    ConfigMap should be consumable from pods in volume
#   vol-sec   Secrets should be consumable from pods in volume
#   vol-dw    Downward API volume should provide podname and labels
#   delete    Pods should be submitted and removed
#   limits    a Pod with CPU and memory limits runs (on illumos the zone's
#             capped-cpu and capped-memory)
#   iso       the isolation the agent reports (UNC_ISOLATION), for the
#             systems listed in ISO, e.g. ISO="illumos=zone freebsd=jail"
set -uo pipefail
ISO=${ISO:-}
NS=${NS:-pods-check}
OSES=${OSES:-linux freebsd illumos}
HELLO=${HELLO:-ghcr.io/tym83/unc-hello:sha-5505615}
TIMEOUT=${TIMEOUT:-180s}
declare -A R

kubectl create ns $NS --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n $NS create configmap chk --from-literal=color=amber --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n $NS create secret generic chk --from-literal=word=parsley --dry-run=client -o yaml | kubectl apply -f - >/dev/null

pod() { # name os restartPolicy args-json [resources]
  local res='{}'
  [ -n "${5:-}" ] && res=$5
  cat <<EOF | kubectl -n $NS apply -f - >/dev/null
apiVersion: v1
kind: Pod
metadata: {name: $1, labels: {check: "$1", os: "$2"}}
spec:
  nodeSelector: {kubernetes.io/os: $2}
  restartPolicy: $3
  containers:
  - name: c
    image: $HELLO
    args: $4
    resources: $res
    env:
    - {name: CHECK_COLOR, valueFrom: {configMapKeyRef: {name: chk, key: color}}}
    - {name: CHECK_WORD, valueFrom: {secretKeyRef: {name: chk, key: word}}}
    - {name: CHECK_POD, valueFrom: {fieldRef: {fieldPath: metadata.name}}}
    - {name: CHECK_NS, valueFrom: {fieldRef: {fieldPath: metadata.namespace}}}
    - {name: CHECK_IP, valueFrom: {fieldRef: {fieldPath: status.podIP}}}
    - {name: CHECK_NODE, valueFrom: {fieldRef: {fieldPath: spec.nodeName}}}
    - {name: CHECK_BOTH, value: "\$(CHECK_COLOR)-\$(CHECK_WORD)"}
    volumeMounts:
    - {name: cfg, mountPath: /etc/cfg}
    - {name: sec, mountPath: /etc/sec}
    - {name: info, mountPath: /etc/podinfo}
  volumes:
  - {name: cfg, configMap: {name: chk}}
  - {name: sec, secret: {secretName: chk}}
  - name: info
    downwardAPI:
      items:
      - {path: name, fieldRef: {fieldPath: metadata.name}}
      - {path: labels, fieldRef: {fieldPath: metadata.labels}}
EOF
}
phase() { # name want
  kubectl -n $NS wait pod/$1 --for=jsonpath="{.status.phase}"=$2 --timeout=$TIMEOUT >/dev/null 2>&1
}
logs() { kubectl -n $NS logs $1 2>/dev/null; }
mark() { # os check ok [detail]
  R[$1,$2]=$([ "$3" = 0 ] && echo PASS || echo FAIL)
  printf '%-8s %-8s %s %s\n' "$1" "$2" "${R[$1,$2]}" "${4:-}"
}

for os in $OSES; do
  pod run-$os $os Never '["-once"]'
  pod fail-$os $os Never '["-cat", "/no/such/file"]'
  pod env-$os $os Never '["-env", "CHECK_"]'
  pod vol-$os $os Never '["-cat", "/etc/cfg/color", "/etc/sec/word", "/etc/podinfo/name", "/etc/podinfo/labels"]'
  pod lim-$os $os Never '["-env", "UNC_ISOLATION"]' '{limits: {cpu: 500m, memory: 512Mi}}'
done
for os in $OSES; do
  phase run-$os Succeeded; ok=$?
  code=$(kubectl -n $NS get pod run-$os -o jsonpath='{.status.containerStatuses[0].state.terminated.exitCode}' 2>/dev/null)
  [ "$ok" = 0 ] && [ "$code" = 0 ]; mark $os run $? "exit=$code"
  logs run-$os | grep -q "unc-hello .*$os/"; mark $os logs $? "$(logs run-$os | grep unc-hello | tail -1 | cut -c1-80)"
  phase fail-$os Failed; ok=$?
  code=$(kubectl -n $NS get pod fail-$os -o jsonpath='{.status.containerStatuses[0].state.terminated.exitCode}' 2>/dev/null)
  [ "$ok" = 0 ] && [ "$code" = 1 ]; mark $os fail $? "exit=$code"
  phase env-$os Succeeded
  e=$(logs env-$os)
  ip=$(kubectl -n $NS get pod env-$os -o jsonpath='{.status.podIP}')
  node=$(kubectl -n $NS get pod env-$os -o jsonpath='{.spec.nodeName}')
  grep -qx CHECK_COLOR=amber <<<"$e"; mark $os env-cm $?
  grep -qx CHECK_WORD=parsley <<<"$e"; mark $os env-sec $?
  grep -qx CHECK_POD=env-$os <<<"$e" && grep -qx CHECK_NS=$NS <<<"$e" && grep -qx "CHECK_IP=$ip" <<<"$e" && grep -qx "CHECK_NODE=$node" <<<"$e"
  mark $os env-dw $? "ip=$ip node=$node"
  grep -qx CHECK_BOTH=amber-parsley <<<"$e"; mark $os expand $?
  phase vol-$os Succeeded
  v=$(logs vol-$os)
  grep -qx /etc/cfg/color=amber <<<"$v"; mark $os vol-cm $?
  grep -qx /etc/sec/word=parsley <<<"$v"; mark $os vol-sec $?
  grep -qx /etc/podinfo/name=vol-$os <<<"$v" && grep -q "os=\"$os\"" <<<"$v"; mark $os vol-dw $?
  phase lim-$os Succeeded; mark $os limits $?
  want=$(tr ' ' '\n' <<<"$ISO" | sed -n "s/^$os=//p")
  if [ -n "$want" ]; then
    got=$(logs lim-$os | sed -n 's/^UNC_ISOLATION=//p')
    [ "$got" = "$want" ]; mark $os iso $? "$got"
  fi
  kubectl -n $NS delete pod run-$os --wait=true --timeout=60s >/dev/null 2>&1 &&
    ! kubectl -n $NS get pod run-$os >/dev/null 2>&1; mark $os delete $?
done

echo
checks="run fail logs env-cm env-sec env-dw expand vol-cm vol-sec vol-dw delete limits"
[ -n "$ISO" ] && checks="$checks iso"
printf '| OS |'; for c in $checks; do printf ' %s |' $c; done; echo
printf '|---|'; for c in $checks; do printf '%s' '---|'; done; echo
for os in $OSES; do
  printf '| %s |' $os
  for c in $checks; do printf ' %s |' "${R[$os,$c]:-}"; done; echo
done
[ "${KEEP:-}" = 1 ] || kubectl delete ns $NS --wait=false >/dev/null
