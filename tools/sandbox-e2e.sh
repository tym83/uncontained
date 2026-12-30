#!/usr/bin/env bash
# Install the applications of the catalog in a namespace of a cluster and check
# that they do what the README says.
#
#   KUBECONFIG=... KUBE_CONTEXT=... TENANT=tenant-x tools/sandbox-e2e.sh <step>...
#
# Steps, in this order when none is named:
#   app        install the application with two Linux machines
#   join       join a machine outside the application with a join link
#   program    a Program becomes Runs on the machines that match it
#   move       a WebAssembly Run continues on another machine when its own goes
#   replace    replace the pod of the control plane: what stays and what is lost
#   storage    the same with a volume, when STORAGE_CLASS is set
#   sites      the handbook and the lab are served
#   artifacts  publish the staged charts inside the namespace, the way the
#              catalog does it in cozy-system; needs the controllers of Flux
#   workbench  install the workbench with all its parts, and delete it
#   clean      uninstall what the other steps have installed
#
# STAGED is the output of marketplace/tools/stage.sh, PRIMES the module that
# web/build.sh makes. HELM_FLAGS go to every installation of the application,
# and SITE_FLAGS to those of the handbook and the lab. Needs kubectl-uncontained.
set -euo pipefail

: "${KUBECONFIG:?}" "${KUBE_CONTEXT:?}" "${TENANT:?}" "${STAGED:?}" "${PRIMES:?}"
app=${APP:-uncontained-demo}
apps=$STAGED/packages/apps
work=$(mktemp -d)
forward=
trap 'kill ${forward:-} 2>/dev/null || true; rm -rf "$work"' EXIT

k() { kubectl --context "$KUBE_CONTEXT" -n "$TENANT" "$@"; }
h() { helm --kube-context "$KUBE_CONTEXT" -n "$TENANT" "$@"; }
u() { KUBECONFIG=$work/admin.conf kubectl "$@"; }
plugin() { KUBECONFIG=$work/admin.conf kubectl-uncontained "$@"; }
step() { printf '\n== %s\n' "$*"; }
ok() { printf 'ok   %s (%ss)\n' "$*" "$SECONDS"; }
die() { echo "FAIL $*" >&2; exit 1; }
# within <seconds> <command>: repeat it until it succeeds.
within() {
  local end=$((SECONDS + $1)); shift
  until "$@" > "$work/last" 2>&1; do
    [ $SECONDS -lt $end ] || { cat "$work/last" >&2; die "not in time: $*"; }
    sleep 1
  done
}

# connect <release>: a kubeconfig for its control plane, through a port-forward.
connect() {
  local tries
  for tries in 1 2 3 4 5; do
    kill ${forward:-} 2>/dev/null || true
    k wait --for=condition=Ready pod -l "app.kubernetes.io/instance=$1,app.kubernetes.io/component=control-plane" --timeout=180s > /dev/null
    # Not k: the process to stop is kubectl, and not the shell around a function.
    kubectl --context "$KUBE_CONTEXT" -n "$TENANT" port-forward "service/$1" 0:443 > "$work/forward" 2>&1 &
    forward=$!
    within 30 grep -q Forwarding "$work/forward"
    k get secret "$1-admin-kubeconfig" -o 'go-template={{index .data "admin.svc" | base64decode}}' > "$work/admin.conf"
    u config set-cluster "$1" --server="https://127.0.0.1:$(grep -oE '127.0.0.1:[0-9]+' "$work/forward" | cut -d: -f2)" \
      --tls-server-name="$1.$TENANT.svc" > /dev/null
    # A port-forward ends with its pod, and with the first error.
    for _ in $(seq 10); do
      u get --raw /readyz > /dev/null 2>&1 && return
      sleep 1
    done
    echo "connecting again after $tries tries"
  done
  die "no connection to $1"
}

ready() { [ "$(u get machine "$1" -o 'jsonpath={.status.conditions[?(@.type=="Ready")].status}')" = True ]; }
not_ready() { ! ready "$1"; }
machine_of() { u get runs -l "uncontained.dev/program=$1" -o 'jsonpath={.items[*].spec.machineName}'; }
running_on() { [ "$(machine_of "$1")" = "$2" ] && [ "$(u get runs -l "uncontained.dev/program=$1" -o 'jsonpath={.items[0].status.phase}')" = Running ]; }
steps_done() { plugin output "$(u get runs -l "uncontained.dev/program=$1" -o 'jsonpath={.items[0].metadata.name}')" | tail -1; }

install() { # release, helm flags...
  local name=$1; shift
  # shellcheck disable=SC2086 # HELM_FLAGS is a list
  h upgrade --install "$name" "$apps/uncontained" ${HELM_FLAGS:-} "$@" --wait --timeout 5m > /dev/null
}

app() {
  step "the application"
  install "$app" --set linuxMachines=2
  connect "$app"
  within 90 ready linux-0
  within 90 ready linux-1
  u get machines
  ok "two Linux machines are Ready"
  KUBECONFIG=/dev/null kubectl --kubeconfig "$work/admin.conf" --as system:serviceaccount:uncontained-system:machine-linux-0 \
    auth can-i create programs > "$work/can" 2>&1 && die "a machine may create Programs"
  k exec "$app-linux-0" -c agent -- ls /etc/uncontained | grep -q token && die "the agent can read the token of the administrator"
  ok "the agent has its own token and not the administrator's"
}

join() {
  step "a machine that joins with a link"
  connect "$app"
  # The link carries the URL that machines outside use, and the CA unless the
  # certificate there is publicly trusted.
  k get secret "$app-admin-kubeconfig" -o 'go-template={{index .data "admin.conf" | base64decode}}' > "$work/outside.conf"
  local link=(--server "$(sed -n 's/^ *server: //p' "$work/outside.conf")")
  grep -q certificate-authority-data "$work/outside.conf" || link+=(--no-ca)
  echo "kubectl uncontained join visitor ${link[*]}"
  plugin join visitor "${link[@]}" 2> /dev/null | grep -o 'uncontained://[^ ]*' | head -1 > "$work/link"
  [ -s "$work/link" ] || die "no join link"
  k create secret generic "$app-visitor" --from-file=link="$work/link" --dry-run=client -o yaml | k apply -f - > /dev/null
  k get statefulset "$app-linux" -o json | python3 -c '
import json, sys
name, spec = sys.argv[1], json.load(sys.stdin)["spec"]["template"]["spec"]
agent = next(c for c in spec["containers"] if c["name"] == "agent")
keep = lambda items: [i for i in items if i["name"] not in ("ca", "admin", "token")]
agent["volumeMounts"] = keep(agent["volumeMounts"])
agent["args"] = ["-state-dir=/state"]
agent["env"] = [e for e in agent["env"] if "valueFrom" not in e] + [{"name": "UNC_JOIN", "valueFrom": {"secretKeyRef": {"name": name, "key": "link"}}}]
spec.update(containers=[agent], volumes=keep(spec["volumes"]))
json.dump({"apiVersion": "v1", "kind": "Pod", "metadata": {"name": name}, "spec": spec}, sys.stdout)' "$app-visitor" | k apply -f - > /dev/null
  within 90 ready visitor
  ok "the machine that got only the link is Ready"
}

program() {
  step "a Program"
  connect "$app"
  u apply -f "$root/examples/hello.yaml"
  local count
  count=$(u get machines -o name | wc -l)
  within 60 sh -c "[ \$(KUBECONFIG=$work/admin.conf kubectl get runs -l uncontained.dev/program=hello --no-headers | grep -c Succeeded) = $count ]"
  u get runs
  plugin output "$(u get runs -l uncontained.dev/program=hello -o 'jsonpath={.items[0].metadata.name}')" | tee "$work/hello"
  grep -q 'hello from Linux' "$work/hello" || die "the output is not that of the program"
  u label machine linux-0 room=server --overwrite > /dev/null
  u get program hello -o json | python3 -c '
import json, sys
p = json.load(sys.stdin)
p["metadata"] = {"name": "chosen"}; p.pop("status", None)
p["spec"]["selector"] = {"matchLabels": {"room": "server"}}
json.dump(p, sys.stdout)' | u apply -f -
  within 60 sh -c "KUBECONFIG=$work/admin.conf kubectl get runs -l uncontained.dev/program=chosen --no-headers | grep -q Succeeded"
  sleep 5
  [ "$(machine_of chosen)" = linux-0 ] || die "a Program with a selector ran on: $(machine_of chosen)"
  ok "a Program runs on every matching machine, and only there"
}

move() {
  step "a Run whose machine goes away"
  connect "$app"
  u create configmap primes-wasm --from-file=primes.wasm="$PRIMES" --dry-run=client -o yaml | u apply --server-side -f - > /dev/null
  u apply -f "$root/examples/wasm/primes.yaml"
  within 60 sh -c "KUBECONFIG=$work/admin.conf kubectl get runs -l uncontained.dev/program=primes --no-headers | grep -q Running"
  sleep 15
  local from before began
  from=$(machine_of primes) before=$(steps_done primes)
  echo "on $from: $before"
  began=$SECONDS
  case $from in
    visitor) k delete pod "$app-visitor" --now ;;
    *) k scale statefulset "$app-linux" --replicas="${from#linux-}"
       [ "$from" = linux-1 ] || k delete pod "$app-linux-1" --ignore-not-found --now ;;
  esac
  within 150 not_ready "$from"
  within 150 sh -c "m=\$(KUBECONFIG=$work/admin.conf kubectl get runs -l uncontained.dev/program=primes -o 'jsonpath={.items[*].spec.machineName}'); [ -n \"\$m\" ] && [ \"\$m\" != $from ]"
  within 60 running_on primes "$(machine_of primes)"
  # shellcheck disable=SC2317 # called by within
  continued() { steps_done primes | grep "/$(machine_of primes):"; }
  within 60 continued
  echo "on $(machine_of primes), $((SECONDS - began)) s later: $(steps_done primes)"
  plugin output "$(u get runs -l uncontained.dev/program=primes -o 'jsonpath={.items[0].metadata.name}')" > "$work/primes"
  grep resumed "$work/primes"
  grep -q "path .*/$from -> " "$work/primes" || die "the Run has started from the beginning"
  k scale statefulset "$app-linux" --replicas=2 > /dev/null
  within 120 ready linux-1
  ok "the Run went from $from to $(machine_of primes)"
}

replace() {
  step "a new pod for the control plane"
  connect "$app"
  local token
  token=$(k get secret "$app-admin-kubeconfig" -o 'go-template={{.data.token}}')
  k delete pod -l "app.kubernetes.io/instance=$app,app.kubernetes.io/component=control-plane" --wait > /dev/null
  k rollout status "deployment/$app" --timeout=180s > /dev/null
  connect "$app" # with the CA and the token of before
  [ "$token" = "$(k get secret "$app-admin-kubeconfig" -o 'go-template={{.data.token}}')" ] || die "the token has changed"
  within 120 ready linux-0
  within 120 ready linux-1
  if [ "${1:-}" = kept ]; then
    u get program kept > /dev/null || die "the Program is lost in spite of the volume"
    ok "with a volume the Programs are still there"
  else
    [ -z "$(u get programs -o name)" ] || die "Programs without a volume are still there"
    ready visitor 2> /dev/null && die "a join link has survived without a volume"
    ok "without a volume the keys are kept and the Linux machines are back; the Programs and the joined machines are lost"
  fi
}

storage() {
  [ -n "${STORAGE_CLASS:-}" ] || { echo "skip storage: STORAGE_CLASS is not set"; return; }
  step "the application with a volume"
  local app=$app-volume
  install "$app" --set "storageClass=$STORAGE_CLASS,size=1Gi"
  connect "$app"
  within 90 ready linux-0
  u create -f - > /dev/null <<'YAML'
{apiVersion: uncontained.dev/v1alpha1, kind: Program, metadata: {name: kept}, spec: {restartPolicy: Never, variants: [{command: [/bin/true]}]}}
YAML
  replace kept
  h uninstall "$app" --wait > /dev/null
}

shows() { k get --raw "/api/v1/namespaces/$TENANT/services/$1:http/proxy$2" | grep -q "$3"; }

sites() {
  step "the handbook and the lab"
  # shellcheck disable=SC2086 # SITE_FLAGS is a list
  h upgrade --install uncontained-handbook-demo "$apps/uncontained-handbook" ${SITE_FLAGS:-} --wait --timeout 3m > /dev/null
  within 20 shows uncontained-handbook-demo /handbook/ '<nav class="chapters"'
  # shellcheck disable=SC2086
  h upgrade --install uncontained-lab-demo "$apps/uncontained-lab" ${SITE_FLAGS:-} ${LAB_FLAGS:-} --wait --timeout 3m > /dev/null
  within 20 shows uncontained-lab-demo /lab/ 'id="exercises"'
  ok "both are served"
}

artifacts() {
  step "the charts as artifacts of $TENANT"
  local chart name file digest image
  image=$(sed -n 's/^image: //p' "$apps/uncontained-handbook/values.yaml")
  mkdir "$work/tgz"
  for chart in "$apps"/*; do
    helm package "$chart" -d "$work/pack" > /dev/null
    mv "$work"/pack/*.tgz "$work/tgz/$(basename "$chart").tgz"
  done
  k create configmap uncontained-artifacts --from-file="$work/tgz" --dry-run=client -o yaml | k apply --server-side --force-conflicts -f - > /dev/null
  k delete pod uncontained-artifacts --ignore-not-found --now > /dev/null # a mounted ConfigMap changes late
  k apply -f - > /dev/null <<YAML
apiVersion: v1
kind: Pod
metadata: {name: uncontained-artifacts, labels: {app: uncontained-artifacts}}
spec:
  automountServiceAccountToken: false
  securityContext: {runAsNonRoot: true, seccompProfile: {type: RuntimeDefault}}
  containers:
    - name: web
      image: $image
      resources: {requests: {cpu: 5m, memory: 16Mi}, limits: {cpu: 50m, memory: 32Mi}}
      securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}
      volumeMounts: [{name: files, mountPath: /usr/share/nginx/html, readOnly: true}]
  volumes: [{name: files, configMap: {name: uncontained-artifacts}}]
---
apiVersion: v1
kind: Service
metadata: {name: uncontained-artifacts}
spec: {selector: {app: uncontained-artifacts}, ports: [{port: 80, targetPort: 8080}]}
YAML
  k wait --for=condition=Ready pod/uncontained-artifacts --timeout=120s > /dev/null
  for file in "$work"/tgz/*.tgz; do
    name=uncontained-apps-default-$(basename "$file" .tgz)
    digest=sha256:$(sha256sum "$file" | cut -d' ' -f1)
    printf '{"apiVersion": "source.toolkit.fluxcd.io/v1", "kind": "ExternalArtifact", "metadata": {"name": "%s"}, "spec": {}}' "$name" | k apply -f - > /dev/null
    k patch externalartifact "$name" --subresource=status --type=merge -p "$(cat <<JSON
{"status": {
  "artifact": {"url": "http://uncontained-artifacts.$TENANT.svc/$(basename "$file")", "path": "$(basename "$file")",
    "revision": "sandbox@$digest", "digest": "$digest", "size": $(wc -c < "$file"), "lastUpdateTime": "$(date -u +%FT%TZ)"},
  "conditions": [{"type": "Ready", "status": "True", "reason": "Sandbox", "message": "published by sandbox-e2e.sh", "lastTransitionTime": "$(date -u +%FT%TZ)"}]}}
JSON
)" > /dev/null
  done
  ok "$(find "$work/tgz" -name '*.tgz' | wc -l) charts"
}

workbench() {
  step "the workbench"
  # shellcheck disable=SC2086 # WORKBENCH_FLAGS is a list
  h upgrade --install uncontained-workbench-demo "$apps/uncontained-workbench" --set "artifactNamespace=$TENANT" ${WORKBENCH_FLAGS:-} > /dev/null
  local part
  for part in app handbook lab; do
    k wait --for=condition=Ready "helmrelease/uncontained-workbench-demo-$part" --timeout=300s
  done
  connect uncontained-workbench-demo-app
  within 90 ready linux-0
  h uninstall uncontained-workbench-demo > /dev/null
  within 120 sh -c "! kubectl --context $KUBE_CONTEXT -n $TENANT get helmrelease,deployment,statefulset,secret -o name | grep uncontained-workbench-demo"
  ok "the workbench installs its three parts, and deleting it deletes them"
}

clean() {
  step "clean"
  k delete pod,secret "$app-visitor" --ignore-not-found > /dev/null
  k delete pod,service,configmap uncontained-artifacts --ignore-not-found > /dev/null
  k delete externalartifact uncontained-apps-default-uncontained{,-handbook,-lab,-workbench} --ignore-not-found > /dev/null 2>&1 || true
  local one
  for one in $(h list -q | grep '^uncontained-.*demo' || true); do h uninstall "$one" --wait; done
}

root=$(cd "$(dirname "$0")/.." && pwd)
[ $# -gt 0 ] || set -- app join program move replace storage sites artifacts workbench
for s in "$@"; do "$s"; done
