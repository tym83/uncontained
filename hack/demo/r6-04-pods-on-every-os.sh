# Cast r6-04-pods-on-every-os: the same image as a Pod on Linux (containerd), FreeBSD (jail),
# illumos (chroot), OpenBSD, NetBSD, macOS and Windows (processes), picked
# by nodeSelector; logs through unc-node-provider; a Service whose
# endpoints span the systems; exec is not available on uncontained Nodes.
. "$(dirname "$0")/lib.sh"
HELLO=${HELLO:-ghcr.io/tym83/unc-hello:sha-e8ca2b5}
OSES=${OSES:-linux freebsd illumos openbsd netbsd darwin windows}
# Pods whose machines the Linux host reaches serve the Service.
REACH=${REACH:-linux freebsd illumos openbsd netbsd}
say "One image index, a variant per OS"
p "kubectl get nodes -L kubernetes.io/os,uncontained.dev/isolation"
for os in $OSES; do
  l=""; [[ " $REACH " == *" $os "* ]] && l="-l app=hello"
  PAUSE=0.3 p "kubectl run hello-$os $l --image=$HELLO --overrides='{\"spec\":{\"nodeSelector\":{\"kubernetes.io/os\":\"$os\"}}}'"
done
PAUSE=0 p "kubectl wait pod --all --for=condition=Ready --timeout=240s >/dev/null; kubectl get pods -o wide | cut -c1-100"
say "Logs come from the Run's output through the provider's kubelet API"
for os in $OSES; do PAUSE=0.3 p "kubectl logs hello-$os | tail -1"; done
say "A Service over the pods that the Linux host can reach"
p "kubectl expose pod hello-linux --name hello --selector app=hello --port 80 --target-port 8080"
PAUSE=0 p "sleep 5; kubectl get endpointslices -l kubernetes.io/service-name=hello -o jsonpath='{range .items[*].endpoints[*]}{.addresses[0]} {.nodeName}{\"\\n\"}{end}'"
p "for i in \$(seq 1 20); do curl -s -m 3 \$(kubectl get svc hello -o jsonpath={.spec.clusterIP}); done | sort | uniq -c"
say "exec: the agents have no interactive channel yet"
p "kubectl exec hello-freebsd -- /unc-hello -once"
p "kubectl delete svc hello; kubectl delete pod --all --wait=false"
