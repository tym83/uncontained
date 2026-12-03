#!/usr/bin/env bash
# Stand disks for uncontained agents, as Cozystack VMDisk apps in tenant-physis.
set -euo pipefail
export KUBECONFIG=${KUBECONFIG_WORKSHOP:-$HOME/workshop.txt}
k() { kubectl --context admin@workshop -n tenant-physis "$@"; }
disk() { # name size source-json
cat <<YAML | k apply -f -
apiVersion: apps.cozystack.io/v1alpha1
kind: VMDisk
metadata: {name: $1}
spec:
  bindImmediately: true
  optical: false
  storage: $2
  storageClass: replicated
  source: $3
YAML
}
disk unc-linux   20Gi '{"image":{"name":"debian-13"}}'
disk unc-freebsd 12Gi '{"http":{"url":"https://download.freebsd.org/releases/VM-IMAGES/15.0-RELEASE/amd64/Latest/FreeBSD-15.0-RELEASE-amd64-BASIC-CLOUDINIT-ufs.qcow2.xz"}}'
disk unc-openbsd 12Gi '{"http":{"url":"https://github.com/hcartiaux/openbsd-cloud-image/releases/download/v8.0_2026-10-26-17-48/openbsd-min.qcow2"}}'
disk unc-netbsd  12Gi '{"http":{"url":"http://10.96.109.112:8080/images/netbsd.qcow2"}}'  # mirrored in unc-files: the external URL broke CDI imports
disk unc-omnios  12Gi '{"http":{"url":"https://downloads.omnios.org/media/stable/omnios-r151060.cloud.qcow2"}}'
disk unc-9front  12Gi '{"http":{"url":"http://10.96.109.112:8080/images/9front.qcow2.gz"}}'  # mirrored from http://9front.org/iso/9front-11952.amd64.qcow2.gz
