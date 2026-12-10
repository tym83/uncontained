# Cast p-01-apiserver-everywhere: the control plane (uncontained-apiserver with embedded etcd),
# built with the patched dependencies of hack/ports.sh, on FreeBSD,
# OpenBSD, NetBSD and illumos; then one of them, on FreeBSD, with agents of
# five systems joined to it. Expects ssh hosts named after the systems and
# their admin kubeconfigs in $KCDIR/<host>.kubeconfig.
. "$(dirname "$0")/lib.sh"
HOSTS=${HOSTS:-freebsd openbsd netbsd omnios}
KCDIR=${KCDIR:-$HOME/cp}
k() { kubectl --kubeconfig "$KCDIR/$1.kubeconfig" "${@:2}"; }
say "uncontained-apiserver with embedded etcd on four systems (k <host> = kubectl --kubeconfig ~/cp/<host>.kubeconfig)"
for h in $HOSTS; do
  PAUSE=0.5 p "ssh -n $h 'uname -sr; ps -o pid,rss,args -p \$(pgrep -f \"[u]ncontained-apiserver --data\" | head -1) | cut -c1-100'"
done
p "k netbsd get --raw '/readyz?verbose' | grep -i 'etcd\|readyz check'"
p "k omnios api-resources --api-group=uncontained.dev"
for h in $HOSTS; do PAUSE=0.3 p "k $h get machines"; done
say "The control plane on FreeBSD, with machines of five systems joined to it"
p "k freebsd get machines -o custom-columns=MACHINE:.metadata.name,OS:.status.os,VERSION:.status.osVersion,RTT-MS:.status.rttMilliseconds"
p "k freebsd apply -f examples/hello.yaml"
PAUSE=0 p "sleep 15; k freebsd get runs -o custom-columns=RUN:.metadata.name,MACHINE:.spec.machineName,PHASE:.status.phase"
for m in debian openbsd netbsd omnios; do
  PAUSE=0.5 p "kubectl-uncontained output hello-$m --kubeconfig $KCDIR/freebsd.kubeconfig | head -3"
done
p "k freebsd delete program hello"
