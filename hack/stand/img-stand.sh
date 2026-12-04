#!/usr/bin/env bash
# Portability stand for images (docs/portability-matrix.md) in a Cozystack
# tenant: one VM per system, prefixed unc-img-. unc-img-cp is a Debian VM
# that builds the binaries, serves them on :8080, runs the control plane
# and a Cloudflare quick tunnel for GitHub-hosted runners. Cloud-init only
# authorizes the stand's SSH key for root; everything else goes over
# `virtctl ssh`.
#   img-stand.sh up <vm>...     vm: cp linux freebsd openbsd netbsd omnios
#   img-stand.sh down <vm>...
#   img-stand.sh sh <vm> <command>
#   img-stand.sh ip <vm>
#   img-stand.sh rootkey <vm>...    let the stand key log in as root (cloud images
#                                   restrict root to "log in as <user>")
#   img-stand.sh sync               copy this working tree to unc-img-cp:/root/src
#   img-stand.sh agent <vm>...      join the VM and start its agent (after img-cp.sh start)
set -euo pipefail
KEYDIR=${KEYDIR:?directory with id_unc_img and id_unc_img.pub}
export KUBECONFIG=${KUBECONFIG_STAND:?kubeconfig of the cluster}  # e.g. ~/workshop.txt with CTX=admin@workshop NS=tenant-physis
CTX=${CTX:-admin@cozystack} NS=${NS:-tenant-uncontained}
k() { kubectl --context "$CTX" -n "$NS" "$@"; }
KEY=$(cat "$KEYDIR/id_unc_img.pub")
SSHO=(-t "-o StrictHostKeyChecking=no" -t "-o UserKnownHostsFile=/dev/null" -t "-o LogLevel=ERROR" -t "-o ServerAliveInterval=30")

url() {
  case $1 in
    cp|linux) echo https://cloud.debian.org/images/cloud/trixie/latest/debian-13-genericcloud-amd64.qcow2 ;;
    freebsd) echo https://download.freebsd.org/releases/VM-IMAGES/15.0-RELEASE/amd64/Latest/FreeBSD-15.0-RELEASE-amd64-BASIC-CLOUDINIT-ufs.qcow2.xz ;;
    openbsd) echo https://github.com/hcartiaux/openbsd-cloud-image/releases/download/v8.0_2026-10-26-17-48/openbsd-min.qcow2 ;;
    netbsd)  echo https://object-storage.public.mtl1.vexxhost.net/swift/v1/1dbafeefbd4f4c80864414a441e72dd2/bsd-cloud-image.org/images/netbsd/10.1/2025-02-15/ufs/netbsd-10.1-2025-02-15.qcow2 ;;
    omnios)  echo https://downloads.omnios.org/media/stable/omnios-r151060.cloud.qcow2 ;;
  esac
}
size() { case $1 in cp) echo 60Gi ;; *) echo 16Gi ;; esac; }
# NetBSD's virtio disk pauses the VM with an I/O error under write load;
# on a SATA bus it does not
bus() { case $1 in netbsd) echo ", bus: sata" ;; esac; }
res() { case $1 in cp) echo "cpu: 4, sockets: 1, memory: 8Gi" ;; *) echo "cpu: 2, sockets: 1, memory: 2Gi" ;; esac; }

userdata() {
  cat <<EOF2
#!/bin/sh
PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:\$PATH
mkdir -p /root/.ssh && chmod 700 /root/.ssh
echo '$KEY' >> /root/.ssh/authorized_keys && chmod 600 /root/.ssh/authorized_keys
for f in /etc/ssh/sshd_config /etc/ssh/sshd_config.d/*.conf; do
  [ -f "\$f" ] && sed -i.bak 's/^#*PermitRootLogin.*/PermitRootLogin prohibit-password/' "\$f"
done
grep -q '^PermitRootLogin' /etc/ssh/sshd_config || echo 'PermitRootLogin prohibit-password' >> /etc/ssh/sshd_config
(service sshd restart || rcctl restart sshd || svcadm restart ssh || /etc/rc.d/sshd restart) >/dev/null 2>&1
EOF2
}

up() {
  local vm=unc-img-$1
  cat <<YAML | k apply -f -
apiVersion: apps.cozystack.io/v1alpha1
kind: VMDisk
metadata: {name: $vm}
spec: {bindImmediately: true, optical: false, storage: $(size $1), storageClass: replicated, source: {http: {url: "$(url $1)"}}}
---
apiVersion: apps.cozystack.io/v1alpha1
kind: VMInstance
metadata: {name: $vm}
spec:
  runStrategy: Always
  instanceProfile: linux
  firmware: {bootloader: bios}
  disks: [{name: $vm$(bus $1)}]
  resources: {$(res $1)}
  external: false
  sshKeys: ["$KEY"]
  cloudInit: |
$(userdata | sed 's/^/    /')
YAML
}

vsh() { virtctl --context "$CTX" -n "$NS" ssh -i "$KEYDIR/id_unc_img" "${SSHO[@]}" root@vmi/vm-instance-unc-img-$1 -c "$2"; }
ipof() { k get vmi vm-instance-unc-img-$1 -o jsonpath='{.status.interfaces[0].ipAddress}'; }

rootkey() {
  local u su=sudo
  case $1 in cp|linux) u=debian ;; openbsd) u=openbsd su=doas ;; netbsd) u=netbsd ;; omnios) u=omnios ;; *) return 0 ;; esac
  sed 's/^    //' <<EOF2 | virtctl --context "$CTX" -n "$NS" ssh -i "$KEYDIR/id_unc_img" "${SSHO[@]}" $u@vmi/vm-instance-unc-img-$1 -c "$su sh -s"
    mkdir -p /root/.ssh
    echo '$KEY' > /root/.ssh/authorized_keys
    chmod 600 /root/.ssh/authorized_keys
    f=/etc/ssh/sshd_config
    grep -q '^PermitRootLogin prohibit-password' \$f || { sed -i.bak 's/^PermitRootLogin.*//' \$f; echo 'PermitRootLogin prohibit-password' >> \$f; }
    (rcctl restart sshd || /etc/rc.d/sshd restart || svcadm restart ssh || systemctl restart ssh) >/dev/null 2>&1
EOF2
}

agent() {
  local vm=$1 m=unc-img-$1 cp tok goos=$1
  case $1 in linux) goos=linux ;; omnios) goos=illumos ;; esac
  cp=$(ipof cp)
  tok=$(vsh cp "sh /root/src/hack/stand/img-cp.sh join $m" | tr -d '\r\n')
  vsh "$vm" "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/usr/gnu/bin
    d=/var/uncontained; mkdir -p \$d
    # OpenBSD's cloud image uses 3 GB of the disk: the rest becomes /data
    # for the image cache (wxallowed, so blink may use its JIT there)
    if [ \$(uname) = OpenBSD ] && ! mount | grep -q ' /data '; then
      printf 'b\\n\\n*\\na d\\n\\n\\n4.2BSD\\nw\\nq\\n' | disklabel -E sd0 >/dev/null 2>&1
      newfs -q /dev/rsd0d >/dev/null && mkdir -p /data && mount -o wxallowed /dev/sd0d /data &&
        echo '/dev/sd0d /data ffs rw,wxallowed 1 2' >> /etc/fstab
      mkdir -p /data/state; [ -e \$d/state ] || ln -s /data/state \$d/state
    fi
    mkdir -p \$d/state
    get() { curl -sfo \"\$2\" \"\$1\" 2>/dev/null || fetch -qo \"\$2\" \"\$1\" 2>/dev/null || wget -qO \"\$2\" \"\$1\" 2>/dev/null || ftp -o \"\$2\" \"\$1\"; }
    [ -f \$d/run.pid ] && kill \$(cat \$d/run.pid) 2>/dev/null; pkill -f '[/]var/uncontained/run[.]sh'; pkill -f '^/var/uncontained/uncontained-agent'; sleep 1
    get http://$cp:8080/agents/uncontained-agent-$goos-amd64 \$d/uncontained-agent && chmod 755 \$d/uncontained-agent
    get http://$cp:8080/ca.crt \$d/ca.crt
    get http://$cp:8080/unc-$goos-amd64 \$d/unc && chmod 755 \$d/unc
    umask 077; printf %s '$tok' > \$d/token
    cat > \$d/run.sh <<RUN
#!/bin/sh
echo \\\$\\\$ > \$d/run.pid
while true; do
  \$d/uncontained-agent -server https://$cp:6443 -token-file \$d/token -ca-file \$d/ca.crt -name $m -labels uncontained.dev/stand=img -state-dir \$d/state >>\$d/agent.log 2>&1
  sleep 5
done
RUN
    chmod 755 \$d/run.sh
    umask 022
    if command -v daemon >/dev/null; then daemon -f \$d/run.sh; else nohup \$d/run.sh >/dev/null 2>&1 & fi
    sleep 3; tail -3 \$d/agent.log"
}

cmd=${1:?up|down|sh|ip|sync|agent|rootkey}; shift
case $cmd in
  up) for v in "$@"; do up "$v"; done ;;
  down) for v in "$@"; do
      k delete vminstances.apps.cozystack.io unc-img-$v --ignore-not-found
      k delete vmdisks.apps.cozystack.io unc-img-$v --ignore-not-found
    done ;;
  sh) vm=$1; shift; vsh "$vm" "$*" ;;
  ip) ipof "$1"; echo ;;
  sync) ( cd "$(dirname "$0")/../.." && COPYFILE_DISABLE=1 tar --exclude=.git --exclude=out -czf - . ) |
      virtctl --context "$CTX" -n "$NS" ssh -i "$KEYDIR/id_unc_img" "${SSHO[@]}" root@vmi/vm-instance-unc-img-cp \
      -c 'rm -rf /root/src && mkdir -p /root/src && cd /root/src && tar -xzf - 2>/dev/null && echo synced' ;;
  agent) for v in "$@"; do agent "$v"; done ;;
  rootkey) for v in "$@"; do rootkey "$v"; done ;;
esac
