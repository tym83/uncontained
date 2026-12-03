#!/usr/bin/env bash
# Scenes for the recordings of the container module (docs/resource-delegation.md).
#   deploy/module/demo.sh before|install|workload|remove
# Runs as root on the stand made by deploy/module/stand.sh.
set -uo pipefail
cd "$(dirname "$0")"
S=${S:-/opt/unc}
export PATH=$S/bin:${BIN:-$S/ours}:$PATH
export KUBECONFIG=$S/admin.kubeconfig
NODE=$(hostname | tr 'A-Z' 'a-z')
say() { printf '\n\033[1;34m# %s\033[0m\n' "$*"; }
run() { printf '\033[1;32m$\033[0m %s\n' "$*"; eval "$@"; sleep "${PAUSE:-1}"; }
procs() { ps -eo pid,rss,args --sort=start_time | awk 'NR==1 || /[u]ncontained-|[k]ube-|[k]ubelet|[e]tcd |[c]ontainerd |[u]nc-module/' | cut -c1-150; }

before() {
  say "The core alone: the generic control plane, no pods, nodes or services"
  run "kubectl get --raw /version | head -4"
  run "kubectl api-resources"
  run "kubectl get apiservices"
  run "systemctl list-units --no-pager --plain --no-legend 'unc-*' | awk '{print \$1, \$4}'"
  say "processes"
  run procs
}

install() {
  say "Install the container module: one ResourceDelegation for core/v1 resources, APIServices for the workload groups"
  run "grep -E '\"kind\"|\"name\": \"(containers|v1\\.apps)\"' $S/module-registration.yaml | cut -c1-120 | head -6"
  run "kubectl apply -f $S/module-registration.yaml"
  sleep 12
  run "kubectl get resourcedelegations"
  run "kubectl get apiservices | grep -v Local"
  run "kubectl api-resources --api-group=''"
  run "kubectl api-resources | wc -l"
  run "systemctl list-units --no-pager --plain --no-legend 'unc-*' | awk '{print \$1, \$4}'"
  say "processes"
  run procs
}

workload() {
  say "Unmodified kubelet, scheduler, controller manager and kubectl, all pointed at the core"
  run "kubectl get nodes -o wide"
  run "kubectl create deployment web --image=registry.k8s.io/e2e-test-images/agnhost:2.53 --replicas=2 -- /agnhost netexec --http-port=8080"
  run "kubectl expose deployment web --port=80 --target-port=8080"
  run "kubectl rollout status deployment/web --timeout=180s"
  run "kubectl get pods,svc,endpointslices -o wide"
  run "kubectl run probe --image=registry.k8s.io/e2e-test-images/agnhost:2.53 --restart=Never --rm -i --command -- /agnhost connect web.default.svc.cluster.local:80 --timeout=5s && echo connected through DNS and the service"
  run "kubectl exec deploy/web -- /agnhost dns-suffix"
  run "kubectl logs deploy/web --tail=3"
  run "(kubectl port-forward deploy/web 18080:8080 >/dev/null 2>&1 &) ; sleep 3; curl -s localhost:18080/hostname; echo; pkill -f 'port-forward deploy/web'"
  run "kubectl get events --field-selector involvedObject.kind=Pod --sort-by=.lastTimestamp | tail -4"
}

remove() {
  say "Machines and Programs of the core: a process on this host, not a container"
  run "kubectl get machines"
  run "kubectl get programs,runs -A"
  run "kubectl uncontained output ticker-$NODE 2>/dev/null | tail -3 || kubectl get run ticker-$NODE -o jsonpath='{.status.output}'"
  say "Remove the container module"
  run "./stand.sh remove 2>&1 | grep -v '^$'"
  run "kubectl api-resources --api-group=''"
  run "kubectl get pods 2>&1 | head -3"
  run "kubectl get apiservices"
  run "systemctl list-units --no-pager --plain --no-legend 'unc-*' | awk '{print \$1, \$4}'"
  run procs
  say "The core and its Programs keep running"
  sleep 10
  run "kubectl get runs -A"
  run "kubectl uncontained output ticker-$NODE 2>/dev/null | tail -3 || kubectl get run ticker-$NODE -o jsonpath='{.status.output}'"
}

for s in "$@"; do "$s"; done
