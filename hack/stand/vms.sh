#!/usr/bin/env bash
# Agent VMs in tenant-physis: one VMInstance per OS, whose cloud-init user
# data (a shell script, so that nuageinit, cloud-init and the OmniOS
# metadata agent all run it) downloads the agent from unc-files, writes the
# machine's token and the CA, and starts the agent against unc-cp.
#   stand/vms.sh up <os>...      os: linux freebsd openbsd netbsd omnios 9front
#   stand/vms.sh down <os>...
set -euo pipefail
cd "$(dirname "$0")"
export KUBECONFIG=${KUBECONFIG_WORKSHOP:-$HOME/workshop.txt}
k() { kubectl --context admin@workshop -n tenant-physis "$@"; }
U() { KUBECONFIG=$PWD/secrets/admin.kubeconfig "$@"; }
FILES=http://$(k get svc unc-files -o jsonpath='{.spec.clusterIP}'):8080
CP=https://$(k get svc unc-cp -o jsonpath='{.spec.clusterIP}'):6443

goos() { case $1 in linux) echo linux;; freebsd) echo freebsd;; openbsd) echo openbsd;; netbsd) echo netbsd;; omnios) echo illumos;; 9front) echo plan9;; esac; }

userdata() { # os machine token
  cat <<EOF2
#!/bin/sh
PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/usr/gnu/bin:\$PATH
d=/var/uncontained; mkdir -p \$d
get() { curl -sfo "\$2" "\$1" 2>/dev/null || fetch -qo "\$2" "\$1" 2>/dev/null || wget -qO "\$2" "\$1" 2>/dev/null || ftp -o "\$2" "\$1"; }
until get $FILES/agents/uncontained-agent-$(goos $1)-amd64 \$d/uncontained-agent; do sleep 5; done
chmod 755 \$d/uncontained-agent
umask 077
printf '%s' '$3' > \$d/token
cat > \$d/ca.crt <<'CA'
$(cat secrets/ca.crt)
CA
cat > \$d/run.sh <<'RUN'
#!/bin/sh
while true; do
  /var/uncontained/uncontained-agent -server $CP -token-file /var/uncontained/token -ca-file /var/uncontained/ca.crt -name $2 -state-dir /var/uncontained/state >>/var/uncontained/agent.log 2>&1
  sleep 5
done
RUN
chmod 755 \$d/run.sh
# FreeBSD kills what nuageinit leaves behind at the end of boot: detach with daemon(8).
if command -v daemon >/dev/null; then daemon -f \$d/run.sh; else nohup \$d/run.sh >/dev/null 2>&1 & fi
EOF2
}

up() {
  local os=$1 m=unc-$1
  local tok; tok=$(U bin/kubectl-uncontained join $m --token-only)
  local ud; ud=$(userdata "$os" "$m" "$tok")
  local boot=bios
  cat <<YAML | k apply -f -
apiVersion: apps.cozystack.io/v1alpha1
kind: VMInstance
metadata: {name: $m}
spec:
  runStrategy: Always
  instanceProfile: ${PROFILE:-linux}
  firmware: {bootloader: $boot}
  disks: [{name: $m}]
  resources: {cpu: ${CPU:-1}, sockets: 1, memory: ${MEM:-1Gi}}
  external: false
  cloudInit: |
$(echo "$ud" | sed 's/^/    /')
YAML
}

cmd=${1:?up|down}; shift
for os in "$@"; do
  case $cmd in
    up) up "$os" ;;
    down) k delete vminstances.apps.cozystack.io unc-$os --ignore-not-found ;;
  esac
done
