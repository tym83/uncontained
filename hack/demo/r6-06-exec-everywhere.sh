# Cast r6-06-exec-everywhere: kubectl exec, attach and port-forward on Pods of every OS. The
# provider's Nodes reach their machines through the reverse tunnels the
# agents open through the core; the macOS and Windows runners are behind
# NAT and a Cloudflare tunnel, and still answer.
. "$(dirname "$0")/lib.sh"
HELLO=${HELLO:-ghcr.io/tym83/unc-hello:sha-dc4a095}
OSES=${OSES:-linux freebsd illumos openbsd netbsd darwin windows}
say "Seven nodes: the kubelet on Linux, unc-node-provider for the rest"
p "kubectl get nodes -L kubernetes.io/os,uncontained.dev/isolation"
p "kubectl get apiservice v1alpha1.tunnel.uncontained.dev"
for os in $OSES; do
  PAUSE=0.2 p "kubectl run hello-$os --image=$HELLO --overrides='{\"spec\":{\"nodeSelector\":{\"kubernetes.io/os\":\"$os\"}}}' -- -access-log"
done
PAUSE=0 p "kubectl wait pod --all --for=condition=Ready --timeout=240s >/dev/null; kubectl get pods -o wide | cut -c1-110"
say "exec without a terminal: output and exit code, in the Pod's jail, chroot or directory"
for os in $OSES; do PAUSE=0.3 p "kubectl exec hello-$os -- /unc-hello -exit 3; echo \"exit code \$?\""; done
say "exec -it: a pty on Unix, a pseudo console on Windows"
for os in freebsd illumos darwin windows; do PAUSE=0.5 p "kubectl exec -it hello-$os -- /unc-hello -tty"; done
say "stdin reaches the command"
p "printf 'one\\ntwo\\n' | kubectl exec -i hello-netbsd -- /unc-hello -echo"
say "As a plain process, the host's own programs are there too"
p "kubectl exec -it hello-openbsd -- sh -c 'uname -sr; stty size'"
p "kubectl exec hello-windows -- cmd /c \"ver & exit 7\"; echo \"exit code \$?\""
say "port-forward and attach reach the runners behind NAT"
p "kubectl port-forward pod/hello-windows 18081:8080 >/dev/null & PF=\$!; kubectl attach hello-windows & AT=\$!; sleep 3"
p "curl -s localhost:18081/; sleep 2; kill \$PF \$AT 2>/dev/null; wait 2>/dev/null"
p "kubectl port-forward pod/hello-darwin 18082:8080 >/dev/null & PF=\$!; sleep 3; curl -s localhost:18082/ | cut -d' ' -f1-3; kill \$PF; wait 2>/dev/null"
PAUSE=0 p "kubectl delete pod --all --wait=false"
