# Cast r1-01-api-resources: the generic control plane has no pods, nodes or services.
. "$(dirname "$0")/lib.sh"
say "uncontained-apiserver: the generic control plane of KEP-4080, Kubernetes v1.37.3"
p "kubectl version 2>/dev/null | grep Server"
p "kubectl api-resources"
p "kubectl api-resources | grep -cE '^(pods|nodes|services|deployments) ' || true"
p "kubectl get pods"
p "kubectl get nodes"
