# Cast r7-05-two-modules: one Pod API served by the stock container module, with Nodes of
# two kinds: a stock kubelet with containerd on Linux, and uncontained
# Machines (FreeBSD, illumos, OpenBSD, NetBSD, macOS, Windows) turned into
# Nodes by unc-node-provider. Runs on the stand of deploy/module/stand.sh.
. "$(dirname "$0")/lib.sh"
HELLO=${HELLO:-ghcr.io/tym83/unc-hello:sha-e8ca2b5}
say "The core delegates core/v1 to the stock module (kube-apiserver v1.37.3)"
p "kubectl get resourcedelegations"
p "systemctl list-units --no-pager --plain --no-legend 'unc-*' | awk '{print \$1, \$4}'"
say "Machines of the core: agents on six operating systems"
p "kubectl get machines -o custom-columns=MACHINE:.metadata.name,OS:.status.os,VERSION:.status.osVersion,CONTAINER:.status.capabilities[0]"
say "Nodes of the module: a kubelet on Linux, unc-node-provider for the rest"
p "kubectl get nodes -o 'custom-columns=NODE:.metadata.name,OS:.status.nodeInfo.operatingSystem,KUBELET:.status.nodeInfo.kubeletVersion,RUNTIME:.status.nodeInfo.containerRuntimeVersion,READY:.status.conditions[?(@.type==\"Ready\")].status'"
p "kubectl -n kube-node-lease get leases"
say "One Deployment, the unchanged scheduler spreads it over both kinds"
p "kubectl create deployment hello --image=$HELLO --replicas=\$(kubectl get nodes --no-headers | wc -l)"
PAUSE=0 p "kubectl rollout status deployment/hello --timeout=180s"
p "kubectl get pods -l app=hello -o custom-columns=POD:.metadata.name,NODE:.spec.nodeName,IP:.status.podIP,PHASE:.status.phase"
say "Behind the uncontained Nodes: Runs of the core, owned by the Pods"
p "kubectl get runs -o custom-columns=RUN:.metadata.name,MACHINE:.spec.machineName,PLATFORM:.spec.platform,PHASE:.status.phase,OWNER:.metadata.ownerReferences[0].kind"
p "kubectl delete deployment hello"
PAUSE=0 p "sleep 15; kubectl get pods,runs"
