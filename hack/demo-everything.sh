#!/usr/bin/env bash
# The whole story on one stand, as one recording (docs/casts/00-everything):
#   1. the generic core alone, no pods;
#   2. the container module installed with one apply, then the second
#      module, unc-node-provider, which turns Machines into Nodes;
#   3. Machines on every OS: Linux, FreeBSD, OpenBSD, NetBSD, illumos,
#      9front, the macOS and Windows runners, the Android emulator;
#   4. one Deployment with a Pod per OS on seven systems, a Service that
#      answers from several of them, exec into a FreeBSD jail and an
#      illumos zone;
#   5. a container with its data moving Linux -> FreeBSD -> Windows -> illumos;
#   6. Chrome moving from the macOS runner to the Android emulator and back;
#   7. the container module removed while the Programs keep running.
#
# Runs as root on the control-plane host of the module stand
# (deploy/module/stand.sh), with the agents and the stand-agent runners
# joined (docs/stand.md):
#   hack/demo-everything.sh prep     reset: module and provider off, no workloads
#   hack/demo-everything.sh play     the scenes (record with asciinema rec -i 2)
#   hack/demo-everything.sh clean    delete the demo's objects
# Environment: S (stand dir, /opt/unc-x), BIN (our binaries), HELLO (image),
# PROVIDER (systemd unit of unc-node-provider), and machine names below.
set -uo pipefail
HERE=$(cd "$(dirname "$0")/.." && pwd)
S=${S:-/opt/unc-x}
export PATH=$S/bin:${BIN:-$S/ours}:/usr/local/sbin:/usr/sbin:/sbin:$PATH KUBECONFIG=${KUBECONFIG:-$S/admin.kubeconfig}
HELLO=${HELLO:-ghcr.io/tym83/unc-hello:sha-dc4a095}
PROVIDER=${PROVIDER:-unc-hero-provider}
LINUX=${LINUX:-x-linux} FREEBSD=${FREEBSD:-x-freebsd} ILLUMOS=${ILLUMOS:-z-omnios}
MAC=${MAC:-gh-macos} WINDOWS=${WINDOWS:-gh-windows} PHONE=${PHONE:-pixel-emulator}
OSES="linux freebsd openbsd netbsd illumos darwin windows"
. "$HERE/hack/demo/lib.sh"

prep() {
  kubectl delete program counter chrome ticker --ignore-not-found --wait=false >/dev/null 2>&1
  kubectl delete deployment hello --ignore-not-found >/dev/null 2>&1
  kubectl delete svc hello --ignore-not-found >/dev/null 2>&1
  kubectl delete pod --all --wait=false >/dev/null 2>&1
  sleep 20
  systemctl stop "$PROVIDER" 2>/dev/null
  kubectl delete nodes --all --wait=false >/dev/null 2>&1 || true
  "$HERE/deploy/module/stand.sh" remove >/dev/null 2>&1
  # The module's processes and the Linux node run, unregistered: to the API
  # the core is alone.
  "$HERE/deploy/module/stand.sh" module >/dev/null 2>&1
  # No kubeconfig: the node step would wait for a Node the core cannot serve yet.
  KUBECONFIG=/nonexistent "$HERE/deploy/module/stand.sh" node >/dev/null 2>&1
  kubectl get resourcedelegations 2>&1 | head -2
}

clean() {
  kubectl delete program counter chrome ticker --ignore-not-found --wait=false
  kubectl delete deployment hello --ignore-not-found; kubectl delete svc hello --ignore-not-found
  kubectl delete pod --all --wait=false
}

on() { # run machine: wait until the Run is on that machine
  for _ in $(seq 120); do kubectl get run "$1" -o jsonpath='{.status.machine}' 2>/dev/null | grep -qx "$2" && return 0; sleep 2; done
  echo "$1 did not reach $2"
}
count() { kubectl get run counter-0 -o jsonpath='{.status.checkpoint.data}' | base64 -d | tar -xzOf - count 2>/dev/null; }
tabs() { kubectl get run chrome-0 -o jsonpath='{.status.checkpoint.data}' | base64 -d | python3 -c 'import json,sys; d=json.load(sys.stdin); print("tabs saved on", d["machine"]); [print("  ", t["url"]) for t in d["tabs"]]' 2>/dev/null || echo "no checkpoint yet"; }
podon() { kubectl get pods -l app=hello -o jsonpath="{range .items[?(@.spec.nodeName==\"$1\")]}{.metadata.name}{end}"; }
export -f on count tabs podon

play() {
  say "1. The core alone: a generic control plane. Machines, Programs, Runs; no pods"
  p "kubectl api-resources --api-group=uncontained.dev; kubectl api-resources | wc -l"
  p "kubectl get pods"

  say "2. Install the container module: one apply registers the stock kube-apiserver behind the core"
  p "kubectl apply -f $S/module-registration.yaml | sed -n 1,3p; sleep 10"
  p "kubectl get resourcedelegations; kubectl api-resources --api-group='' | wc -l"
  say "   and the second module, unc-node-provider: every Machine not on Linux becomes a Node (Linux keeps the stock kubelet)"
  p "systemctl start $PROVIDER; sleep 15; kubectl get nodes -L kubernetes.io/os,uncontained.dev/isolation"

  say "3. Machines on every OS, each running the same agent"
  p "kubectl get machines -o custom-columns=MACHINE:.metadata.name,OS:.status.os,ARCH:.status.arch,READY:.status.conditions[0].status,VERSION:.status.osVersion | cut -c1-110"

  say "4. One Deployment, one Pod per OS: the stock scheduler spreads it over seven systems"
  cat > /tmp/hello-deploy.yaml <<YAML
apiVersion: apps/v1
kind: Deployment
metadata: {name: hello}
spec:
  replicas: 7
  selector: {matchLabels: {app: hello}}
  template:
    metadata: {labels: {app: hello}}
    spec:
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms: [{matchExpressions: [{key: kubernetes.io/os, operator: In, values: [$(echo $OSES | tr ' ' ,)]}, {key: kubernetes.io/hostname, operator: NotIn, values: [$PHONE]}]}]
      topologySpreadConstraints:
      - {maxSkew: 1, topologyKey: kubernetes.io/os, whenUnsatisfiable: DoNotSchedule, labelSelector: {matchLabels: {app: hello}}}
      containers: [{name: hello, image: $HELLO, args: [-access-log], ports: [{containerPort: 8080}]}]
YAML
  # The emulator's Node says linux too; its app sandbox cannot exec files
  # from the app's data directory, so the Deployment keeps off it.
  p "grep -A1 -E 'replicas|topologyKey|image' /tmp/hello-deploy.yaml | grep -v '^--'"
  PAUSE=0 p "kubectl apply -f /tmp/hello-deploy.yaml; kubectl rollout status deploy/hello --timeout=300s >/dev/null; kubectl get pods -o wide | cut -c1-120"
  say "   a Service over the Pods the Linux host routes to"
  p "for n in \$(kubectl get pods -l app=hello -o jsonpath='{.items[*].spec.nodeName}'); do case \$n in $MAC|$WINDOWS) ;; *) kubectl label pod \$(podon \$n) route=lan >/dev/null;; esac; done; kubectl expose deploy hello --port 80 --target-port 8080 --selector app=hello,route=lan"
  p "IP=\$(kubectl get svc hello -o jsonpath={.spec.clusterIP}); for i in \$(seq 30); do curl -s -m 2 \$IP | cut -d' ' -f3,5-; done | sort | uniq -c"
  say "   exec into a FreeBSD jail and an illumos zone"
  p "kubectl exec \$(podon $FREEBSD) -- /unc-hello -once; kubectl exec -it \$(podon $FREEBSD) -- /unc-hello -tty"
  p "kubectl run hello-zone --image=$HELLO --overrides='{\"spec\":{\"nodeName\":\"$ILLUMOS\"}}' -- -access-log >/dev/null; kubectl wait pod hello-zone --for=condition=Ready --timeout=180s >/dev/null"
  p "kubectl exec hello-zone -- /unc-hello -once; kubectl get pod hello-zone -o jsonpath='{.status.podIP}{\"\\n\"}'"

  say "5. A container with its data moves Linux -> FreeBSD -> Windows -> illumos"
  cat > /tmp/counter.yaml <<YAML
apiVersion: uncontained.dev/v1alpha1
kind: Program
metadata: {name: counter}
spec:
  replicas: 1
  image: $HELLO
  platforms: [linux/amd64, freebsd/amd64, windows/amd64, illumos/amd64]
  state: {adapter: volume, intervalSeconds: 5}
  variants: [{args: [-tick, 2s], env: [{name: PORT, value: "18090"}]}]
  restartPolicy: Always
YAML
  p "kubectl apply -f /tmp/counter.yaml; kubectl uncontained move counter-0 --to $LINUX >/dev/null 2>&1; on counter-0 $LINUX; sleep 20; kubectl uncontained output counter-0 | tail -1"
  for m in $FREEBSD $WINDOWS $ILLUMOS; do
    PAUSE=0.5 p "echo count=\$(count) saved; kubectl uncontained move counter-0 --to $m; on counter-0 $m; sleep 25; kubectl uncontained output counter-0 | tail -1"
  done
  p "kubectl get run counter-0 -o jsonpath='{range .status.history[*]}{.os}/{.machine}  ({.reason}){\"\\n\"}{end}'"

  say "6. Chrome is a Program too: its tabs move from the macOS runner to the Android emulator and back"
  cat > /tmp/chrome.yaml <<YAML
apiVersion: uncontained.dev/v1alpha1
kind: Program
metadata: {name: chrome}
spec:
  replicas: 1
  restartPolicy: Always
  app: {name: google-chrome, minMajor: 110, args: [https://cozystack.io/, https://kubernetes.io/docs/concepts/architecture/, https://github.com/tym83/uncontained]}
  state: {adapter: chrome-cdp, intervalSeconds: 10}
YAML
  p "kubectl apply -f /tmp/chrome.yaml; kubectl uncontained move chrome-0 --to $MAC >/dev/null 2>&1; on chrome-0 $MAC; sleep 25; tabs"
  p "kubectl uncontained move chrome-0 --to $PHONE; on chrome-0 $PHONE; sleep 50; kubectl uncontained output chrome-0 | grep -E 'restoring|opened'; tabs"
  p "kubectl uncontained move chrome-0 --to $MAC; on chrome-0 $MAC; sleep 25; tabs"

  say "7. Remove the container module: Pods and Nodes are gone, the core and its Programs keep running"
  p "systemctl stop $PROVIDER; $HERE/deploy/module/stand.sh remove >/dev/null 2>&1; kubectl get pods 2>&1 | head -1"
  p "sleep 10; kubectl get runs -o custom-columns=RUN:.metadata.name,MACHINE:.status.machine,OS:.status.os,PHASE:.status.phase"
  p "kubectl uncontained output counter-0 | tail -1; tabs | head -2"
}

for s in "$@"; do "$s"; done
