#!/usr/bin/env bash
# End to end on one Linux machine: the apiserver with embedded etcd, one
# joined agent, a Program whose Run must reach Succeeded, then garbage
# collection of the Run when the Program is deleted.
#   hack/integration.sh BIN-DIR
set -euo pipefail
BIN=$(cd "${1:?bin dir}" && pwd)
W=$(mktemp -d)
LOG=$BIN
cleanup() { kill $(jobs -p) 2>/dev/null || true; }
trap cleanup EXIT
"$BIN/uncontained-apiserver" --data-dir "$W/data" --embedded-etcd-dir "$W/etcd" --secure-port 16443 --embedded-etcd-port 12379 \
  >"$LOG/apiserver.log" 2>&1 &
export KUBECONFIG=$W/data/admin.kubeconfig
for i in $(seq 1 120); do
  [ -f "$KUBECONFIG" ] && kubectl get --raw /readyz >/dev/null 2>&1 && break
  sleep 1
done
sed -i 's#127.0.0.1:6443#127.0.0.1:16443#' "$KUBECONFIG" 2>/dev/null || true
kubectl get --raw /readyz; echo
for i in $(seq 1 90); do kubectl get ns uncontained-system >/dev/null 2>&1 && break; sleep 1; done
echo "## api-resources"
kubectl api-resources | tee "$LOG/api-resources.txt"
if grep -E '^(pods|nodes|services) ' "$LOG/api-resources.txt"; then echo "unexpected container resources"; exit 1; fi
echo "## join and start an agent"
(umask 077; "$BIN/kubectl-uncontained" join ci-linux > "$W/join")
"$BIN/uncontained-agent" -join-file "$W/join" -state-dir "$W/agent" >"$LOG/agent.log" 2>&1 &
kubectl wait --for=jsonpath='{.status.conditions[0].status}'=True machine/ci-linux --timeout=60s
kubectl get machines -o wide
echo "## program"
kubectl apply -f examples/hello.yaml
for i in $(seq 1 60); do
  ph=$(kubectl get run hello-ci-linux -o jsonpath='{.status.phase}' 2>/dev/null || true)
  [ "$ph" = Succeeded ] && break
  [ "$ph" = Failed ] && { kubectl get run hello-ci-linux -o yaml; exit 1; }
  sleep 1
done
kubectl get runs -o wide
"$BIN/kubectl-uncontained" output hello-ci-linux
[ "$(kubectl get run hello-ci-linux -o jsonpath='{.status.phase}')" = Succeeded ]
echo "## garbage collection"
kubectl delete program hello
for i in $(seq 1 60); do [ -z "$(kubectl get runs -o name)" ] && break; sleep 1; done
kubectl get runs
[ -z "$(kubectl get runs -o name)" ]
echo "## machine goes NotReady when the agent stops"
kill %2
kubectl wait --for=jsonpath='{.status.conditions[0].status}'=False machine/ci-linux --timeout=90s
kubectl get machines
echo PASS
