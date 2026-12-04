#!/usr/bin/env bash
# The pod CIDR of illumos zones (10.250.0.0/24 behind an illumos machine)
# reached from the Linux host through a VXLAN link (UDP 4789; Linux vxlan,
# illumos overlay with the direct plugin of varpd): kube-ovn delivers to a
# VM only the addresses it assigned to it, so a plain route to the zones'
# subnet via the VM is dropped, and so is IP-in-IP (protocol 4).
# Runs on the Linux host, as a user with sudo there and an ssh key for
# the illumos machine (user with sudo).
#   ZIP=<illumos machine ip> [ZUSER=omnios] [ZKEY=~/.ssh/id_unc_mod] hack/stand/zones-vxlan.sh up|down
set -euo pipefail
CP=$(ip -4 route get 1.1.1.1 | sed -n 's/.* src \([0-9.]*\).*/\1/p')
SSH="ssh -n -i ${ZKEY:-$HOME/.ssh/id_unc_mod} -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR ${ZUSER:-omnios}@$ZIP"
up() {
  sudo ip link del unczt 2>/dev/null || true
  sudo ip link add unczt type vxlan id 4251 remote $ZIP local $CP dstport 4789
  sudo ip link set unczt mtu 1350
  sudo ip addr add 10.251.0.1/30 dev unczt
  sudo ip link set unczt up
  sudo ip route replace 10.250.0.0/24 via 10.251.0.2 dev unczt src 10.251.0.1
  # An overlay link carries no IP itself: the address goes on a VNIC over it.
  $SSH "sudo sh -c 'ipadm delete-if uncztv0 2>/dev/null; dladm delete-vnic -t uncztv0 2>/dev/null; dladm delete-overlay unczt0 2>/dev/null
    svcadm enable -s varpd
    dladm create-overlay -t -e vxlan -s direct -v 4251 -p vxlan/listen_ip=$ZIP -p direct/dest_ip=$CP -p direct/dest_port=4789 -p mtu=1350 unczt0 &&
    dladm create-vnic -t -l unczt0 uncztv0 &&
    ipadm create-if -t uncztv0 && ipadm create-addr -t -T static -a 10.251.0.2/30 uncztv0/v4 &&
    route -n add -net 10.120.0.0/16 10.251.0.1 >/dev/null; route -n add -net 10.112.0.0/16 10.251.0.1 >/dev/null
    ipadm set-ifprop -t -p forwarding=on -m ipv4 uncztv0; ipadm set-ifprop -t -p forwarding=on -m ipv4 uncgw0; echo tunnel up'"
}
down() {
  sudo ip link del unczt 2>/dev/null || true
  $SSH "sudo sh -c 'route -n delete -net 10.120.0.0/16 10.251.0.1; route -n delete -net 10.112.0.0/16 10.251.0.1; ipadm delete-if uncztv0; dladm delete-vnic -t uncztv0; dladm delete-overlay unczt0; svcadm disable varpd'" || true
}
"$@"
