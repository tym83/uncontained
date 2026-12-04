#!/usr/bin/env bash
# The core and the container module on one Linux host (a GitHub Actions
# runner in CI), every component a systemd unit:
#
#   core    unc-core               uncontained-apiserver (generic control
#                                  plane, embedded etcd), listens on $IP:6443
#   module  unc-mod-etcd           etcd of the module, 127.0.0.1:2389
#           unc-mod-apiserver      stock kube-apiserver, 127.0.0.2:6443
#           unc-mod-mirror         namespaces and service accounts core -> module
#           unc-mod-kcm            stock kube-controller-manager  } pointed at
#           unc-mod-scheduler      stock kube-scheduler           } the core
#           unc-mod-containerd     containerd (CRI)               }
#           unc-mod-kubelet        stock kubelet                  }
#           unc-mod-proxy          stock kube-proxy               }
#
# Usage (as root):  BIN=<dir with our binaries> deploy/module/stand.sh <step>...
# CORE_ARGS adds flags to the core (e.g. --authentication-config for the
# GitHub OIDC tokens of docs/github-oidc.md).
# Steps: fetch pki core module regfile install node addons remove status
#
# Several hosts: run everything but `node` on the control-plane host, then
# `nodecert <name>...` there; copy $S/bundle-<name>.tgz to each node,
# unpack it into $S and run `fetch overlay node` with CORE_IP=<cp address>,
# NODE_CIDR=<its pod subnet> and PEERS="<ip>=<pod subnet or -> ..." (every
# other host, the control plane included, so that it reaches the pods).
set -euo pipefail
cd "$(dirname "$0")"
HERE=$PWD
S=${S:-/opt/unc}
BIN=${BIN:-$S/ours}
K8S=${K8S:-v1.37.3}
IP=${IP:-$(ip -4 route get 1.1.1.1 | sed -n 's/.* src \([0-9.]*\).*/\1/p')}
NODE=$(hostname | tr 'A-Z' 'a-z')
SVC_CIDR=10.112.0.0/16
POD_CIDR=10.120.0.0/16
NODE_CIDR=${NODE_CIDR:-10.120.0.0/24}
CORE_IP=${CORE_IP:-$IP}
PEERS=${PEERS:-}
DNS_IP=10.112.0.10
ISSUER=${ISSUER:-https://kubernetes.default.svc.cluster.local}
MOD_IP=127.0.0.2
MOD_HOST=unc-mod-api.kube-system.svc
export PATH=$S/bin:$BIN:$PATH
export KUBECONFIG=$S/admin.kubeconfig

log() { printf '\n=== %s\n' "$*"; }
gh_latest() { # owner/repo [prefix]: the latest release tag
  curl -fsSL ${GITHUB_TOKEN:+-H "Authorization: Bearer $GITHUB_TOKEN"} "https://api.github.com/repos/$1/releases/latest" |
    python3 -c 'import json,sys; print(json.load(sys.stdin)["tag_name"])'
}
unit() { # name args...: run a command as a transient systemd unit
  local n=$1; shift
  systemctl stop "$n" 2>/dev/null || true
  systemctl reset-failed "$n" 2>/dev/null || true
  systemd-run --quiet --unit "$n" --property=Restart=on-failure --property=RestartSec=2 \
    --setenv=PATH="$PATH" "$@"
}
wait_url() { # url curl-args...
  local u=$1; shift
  for _ in $(seq 1 120); do curl -fsk "$@" "$u" >/dev/null 2>&1 && return 0; sleep 1; done
  echo "timeout waiting for $u"; return 1
}

fetch() {
  log "fetch stock binaries ($K8S)"
  mkdir -p $S/bin /opt/cni/bin
  for b in kube-apiserver kube-controller-manager kube-scheduler kubelet kube-proxy kubectl; do
    [ -x $S/bin/$b ] || curl -fsSLo $S/bin/$b https://dl.k8s.io/release/$K8S/bin/linux/amd64/$b
    chmod +x $S/bin/$b
  done
  local v
  if [ ! -x $S/bin/etcd ]; then
    v=${ETCD:-$(gh_latest etcd-io/etcd)}
    curl -fsSL https://github.com/etcd-io/etcd/releases/download/$v/etcd-$v-linux-amd64.tar.gz | tar -xz -C $S/bin --strip-components=1 etcd-$v-linux-amd64/etcd
  fi
  if [ ! -x $S/bin/containerd ]; then
    v=${CONTAINERD:-$(gh_latest containerd/containerd)}
    curl -fsSL https://github.com/containerd/containerd/releases/download/$v/containerd-${v#v}-linux-amd64.tar.gz | tar -xz -C $S/bin --strip-components=1
  fi
  if [ ! -x $S/bin/runc ]; then
    v=${RUNC:-$(gh_latest opencontainers/runc)}
    curl -fsSLo $S/bin/runc https://github.com/opencontainers/runc/releases/download/$v/runc.amd64 && chmod +x $S/bin/runc
  fi
  if [ ! -x /opt/cni/bin/bridge ]; then
    v=${CNI:-$(gh_latest containernetworking/plugins)}
    curl -fsSL https://github.com/containernetworking/plugins/releases/download/$v/cni-plugins-linux-amd64-$v.tgz | tar -xz -C /opt/cni/bin
  fi
  if [ ! -x $S/bin/crictl ]; then
    v=${CRICTL:-$(gh_latest kubernetes-sigs/cri-tools)}
    curl -fsSL https://github.com/kubernetes-sigs/cri-tools/releases/download/$v/crictl-$v-linux-amd64.tar.gz | tar -xz -C $S/bin
  fi
  for b in kube-apiserver kubelet etcd containerd runc; do printf '%-16s %s\n' $b "$($S/bin/$b --version 2>&1 | head -1)"; done
}

# --- certificates -----------------------------------------------------------
newca() { # dir cn
  mkdir -p $1
  openssl ecparam -name prime256v1 -genkey -noout -out $1/ca.key
  openssl req -x509 -new -key $1/ca.key -subj "/CN=$2" -days 3650 -out $1/ca.crt \
    -addext basicConstraints=critical,CA:TRUE -addext keyUsage=critical,keyCertSign,cRLSign,digitalSignature
}
cert() { # cadir out cn o usage [sans]
  local ca=$1 out=$2 cn=$3 o=$4 usage=$5 sans=${6:-}
  local subj="/CN=$cn"; [ -n "$o" ] && subj="/O=$o/CN=$cn"
  openssl ecparam -name prime256v1 -genkey -noout -out $out.key
  openssl req -new -key $out.key -subj "$subj" -out $out.csr
  {
    echo "basicConstraints=CA:FALSE"
    echo "keyUsage=critical,digitalSignature,keyEncipherment"
    echo "extendedKeyUsage=$usage"
    [ -n "$sans" ] && echo "subjectAltName=$sans"
  } > $out.ext
  openssl x509 -req -in $out.csr -CA $ca/ca.crt -CAkey $ca/ca.key -CAcreateserial -days 3650 -extfile $out.ext -out $out.crt 2>/dev/null
  rm -f $out.csr $out.ext
}
kc() { # out server ca cert key
  cat > $1 <<EOF
apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: "$2", certificate-authority: "$3"}}]
users: [{name: u, user: {client-certificate: "$4", client-key: "$5"}}]
contexts: [{name: c, context: {cluster: c, user: u}}]
current-context: c
EOF
}

pki() {
  log "certificates"
  [ -f $S/core/ca.crt ] && { echo "already made"; return; }
  # The core's CA: the core makes its serving certificate, token and
  # service account keys from it in --data-dir; it also signs the client
  # certificates of the module's components.
  newca $S/core uncontained-ca
  newca $S/fp front-proxy-ca                # core -> module identity headers
  newca $S/modca unc-module-ca              # the module's serving certificate
  mkdir -p $S/pki
  cert $S/fp $S/pki/front-proxy-client front-proxy-client "" clientAuth
  cert $S/modca $S/pki/mod-serving unc-mod-api "" serverAuth "DNS:$MOD_HOST,IP:$MOD_IP"
  cert $S/core $S/pki/mod-webhook system:unc-module "" clientAuth
  cert $S/core $S/pki/mod-kubelet-client kube-apiserver-kubelet-client "" clientAuth
  cert $S/core $S/pki/mod-admin unc-module-admin system:masters clientAuth
  cert $S/core $S/pki/mirror-core unc-module-mirror "" clientAuth
  cert $S/core $S/pki/kcm system:kube-controller-manager "" clientAuth
  cert $S/core $S/pki/scheduler system:kube-scheduler "" clientAuth
  cert $S/core $S/pki/proxy system:kube-proxy "" clientAuth
  local core=https://$CORE_IP:6443 mod=https://$MOD_IP:6443
  kc $S/pki/kcm.kubeconfig $core $S/core/ca.crt $S/pki/kcm.crt $S/pki/kcm.key
  kc $S/pki/scheduler.kubeconfig $core $S/core/ca.crt $S/pki/scheduler.crt $S/pki/scheduler.key
  kc $S/pki/proxy.kubeconfig $core $S/core/ca.crt $S/pki/proxy.crt $S/pki/proxy.key
  kc $S/pki/mirror-core.kubeconfig $core $S/core/ca.crt $S/pki/mirror-core.crt $S/pki/mirror-core.key
  kc $S/pki/mod-admin.kubeconfig $mod $S/modca/ca.crt $S/pki/mod-admin.crt $S/pki/mod-admin.key
  # The module's webhooks: TokenReview and SubjectAccessReview in the core.
  kc $S/pki/authn-webhook.kubeconfig $core/apis/authentication.k8s.io/v1/tokenreviews $S/core/ca.crt $S/pki/mod-webhook.crt $S/pki/mod-webhook.key
  kc $S/pki/authz-webhook.kubeconfig $core/apis/authorization.k8s.io/v1/subjectaccessreviews $S/core/ca.crt $S/pki/mod-webhook.crt $S/pki/mod-webhook.key
}

# nodecert makes a node's kubelet certificate and a bundle with all a node
# needs from the control plane.
nodecert() {
  local n
  for n in "${@:-$NODE}"; do
    cert $S/core $S/pki/kubelet-$n system:node:$n system:nodes clientAuth
    kc $S/pki/kubelet-$n.kubeconfig https://$CORE_IP:6443 $S/core/ca.crt $S/pki/kubelet-$n.crt $S/pki/kubelet-$n.key
    tar -C $S -czf $S/bundle-$n.tgz core/ca.crt pki/kubelet-$n.crt pki/kubelet-$n.key pki/kubelet-$n.kubeconfig \
      pki/proxy.crt pki/proxy.key pki/proxy.kubeconfig
    echo "bundle for $n: $S/bundle-$n.tgz"
  done
}

# overlay connects the pod subnets of several hosts with VXLAN, for clouds
# that drop packets from addresses other than the VM's own.
overlay() {
  [ -n "$PEERS" ] || return 0
  log "overlay: VXLAN to $PEERS"
  local dev mtu p ip cidr
  dev=$(ip -4 route get 1.1.1.1 | sed -n 's/.* dev \([^ ]*\).*/\1/p')
  mtu=$(cat /sys/class/net/$dev/mtu)
  ip link del unc-vx 2>/dev/null || true
  ip link add unc-vx type vxlan id 4120 dev $dev dstport 4789 local $IP
  ip link set unc-vx mtu $((mtu - 50)) up
  ip addr add 10.121.255.$(echo $IP | cut -d. -f4)/24 dev unc-vx 2>/dev/null || true
  for p in $PEERS; do
    ip=${p%%=*}; cidr=${p#*=}
    bridge fdb append 00:00:00:00:00:00 dev unc-vx dst $ip
    [ "$cidr" = - ] || ip route replace $cidr via 10.121.255.$(echo $ip | cut -d. -f4) dev unc-vx
  done
  echo $((mtu - 50)) > $S/overlay-mtu
}

# --- the core ---------------------------------------------------------------
core() {
  log "core: uncontained-apiserver on $IP:6443"
  unit unc-core $BIN/uncontained-apiserver --data-dir $S/core --embedded-etcd-dir $S/core-etcd \
    --bind-address $IP --advertise-address $IP \
    --tls-san "$IP,10.112.0.1,kubernetes,kubernetes.default,kubernetes.default.svc,kubernetes.default.svc.cluster.local" \
    --client-ca-file $S/core/ca.crt \
    --proxy-client-cert-file $S/pki/front-proxy-client.crt --proxy-client-key-file $S/pki/front-proxy-client.key \
    --requestheader-client-ca-file $S/fp/ca.crt --requestheader-allowed-names front-proxy-client \
    --requestheader-username-headers X-Remote-User --requestheader-group-headers X-Remote-Group \
    --requestheader-extra-headers-prefix X-Remote-Extra- \
    --service-account-max-token-expiration=8760h \
    --service-account-issuer $ISSUER ${CORE_ARGS:-}
  for _ in $(seq 1 60); do [ -f $S/core/admin.kubeconfig ] && break; sleep 1; done
  sed "s#https://127.0.0.1:[0-9]*#https://$IP:6443#" $S/core/admin.kubeconfig > $S/admin.kubeconfig
  for _ in $(seq 1 120); do kubectl get --raw /readyz >/dev/null 2>&1 && break; sleep 1; done
  kubectl get --raw /readyz; echo
  # The core's own bootstrap (namespaces, uncontained CRDs) runs after start.
  for _ in $(seq 1 90); do
    kubectl get ns kube-system uncontained-system >/dev/null 2>&1 &&
      kubectl get crd resourcedelegations.uncontained.dev programs.uncontained.dev machines.uncontained.dev >/dev/null 2>&1 && break
    sleep 1
  done
  sleep 3
  kubectl apply -f $HERE/manifests/core-rbac.yaml
}

# --- the module ---------------------------------------------------------------
module() {
  log "module: etcd, kube-apiserver, mirror, controller manager, scheduler"
  grep -q "$MOD_HOST" /etc/hosts || echo "$MOD_IP $MOD_HOST" >> /etc/hosts
  unit unc-mod-etcd etcd --name unc-mod --data-dir $S/mod-etcd \
    --listen-client-urls http://127.0.0.1:2389 --advertise-client-urls http://127.0.0.1:2389 \
    --listen-peer-urls http://127.0.0.1:2390 --initial-advertise-peer-urls http://127.0.0.1:2390 \
    --initial-cluster unc-mod=http://127.0.0.1:2390
  wait_url http://127.0.0.1:2389/health
  unit unc-mod-apiserver kube-apiserver \
    --bind-address $MOD_IP --secure-port 6443 --advertise-address $IP \
    --etcd-servers http://127.0.0.1:2389 \
    --tls-cert-file $S/pki/mod-serving.crt --tls-private-key-file $S/pki/mod-serving.key \
    --client-ca-file $S/core/ca.crt \
    --requestheader-client-ca-file $S/fp/ca.crt --requestheader-allowed-names front-proxy-client \
    --requestheader-username-headers X-Remote-User --requestheader-group-headers X-Remote-Group \
    --requestheader-extra-headers-prefix X-Remote-Extra- \
    --authentication-token-webhook-config-file $S/pki/authn-webhook.kubeconfig --authentication-token-webhook-version v1 \
    --authorization-mode Webhook --authorization-webhook-config-file $S/pki/authz-webhook.kubeconfig \
    --authorization-webhook-version v1 --authorization-webhook-cache-authorized-ttl 10s \
    --authorization-webhook-cache-unauthorized-ttl 1s \
    --service-account-issuer $ISSUER \
    --service-account-key-file $S/core/sa.pub --service-account-signing-key-file $S/core/sa.key \
    --service-cluster-ip-range $SVC_CIDR --allow-privileged=true \
    --kubelet-client-certificate $S/pki/mod-kubelet-client.crt --kubelet-client-key $S/pki/mod-kubelet-client.key \
    --kubelet-preferred-address-types InternalIP,Hostname \
    --enable-admission-plugins NodeRestriction
  wait_url https://$MOD_IP:6443/readyz --cacert $S/modca/ca.crt --cert $S/pki/mod-admin.crt --key $S/pki/mod-admin.key
  unit unc-mod-mirror $BIN/unc-module-mirror -core-kubeconfig $S/pki/mirror-core.kubeconfig \
    -module-kubeconfig $S/pki/mod-admin.kubeconfig
  # The workload controllers and the scheduler talk to the core, which
  # forwards to the module what is the module's.
  unit unc-mod-kcm kube-controller-manager --kubeconfig $S/pki/kcm.kubeconfig \
    --authentication-kubeconfig $S/pki/kcm.kubeconfig --authorization-kubeconfig $S/pki/kcm.kubeconfig \
    --controllers '*,-namespace-controller,-garbage-collector-controller' --use-service-account-credentials \
    --root-ca-file $S/core/ca.crt --service-account-private-key-file $S/core/sa.key \
    --cluster-signing-cert-file $S/core/ca.crt --cluster-signing-key-file $S/core/ca.key \
    --allocate-node-cidrs --cluster-cidr $POD_CIDR --node-cidr-mask-size 24 --service-cluster-ip-range $SVC_CIDR \
    --leader-elect=false --bind-address 127.0.0.1
  unit unc-mod-scheduler kube-scheduler --kubeconfig $S/pki/scheduler.kubeconfig \
    --authentication-kubeconfig $S/pki/scheduler.kubeconfig --authorization-kubeconfig $S/pki/scheduler.kubeconfig \
    --leader-elect=false --bind-address 127.0.0.1
}

# --- install: register the module in the core ------------------------------------
# regfile writes $S/module-registration.yaml: the ResourceDelegation and
# one APIService per group-version the module serves and the core does not.
regfile() {
  local ca; ca=$(base64 -w0 $S/modca/ca.crt)
  S=$S python3 - "$ca" > $S/module-registration.yaml <<'PY'
import json, os, subprocess, sys
ca = sys.argv[1]
S = os.environ.get("S", "/opt/unc")
def apis(kc):
    return json.loads(subprocess.check_output(["kubectl", "--kubeconfig", kc, "get", "--raw", "/apis"]))
mod = apis(S + "/pki/mod-admin.kubeconfig")
core = {g["name"] for g in apis(S + "/admin.kubeconfig")["groups"]}
svc = {"namespace": "kube-system", "name": "unc-mod-api", "port": 6443}
docs = [{
    "apiVersion": "uncontained.dev/v1alpha1", "kind": "ResourceDelegation",
    "metadata": {"name": "containers", "labels": {"uncontained.dev/module": "containers"}},
    "spec": {"group": "", "version": "v1", "service": svc, "caBundle": ca, "resources": [
        "pods", "nodes", "services", "endpoints", "persistentvolumes", "persistentvolumeclaims",
        "replicationcontrollers", "podtemplates", "limitranges", "componentstatuses", "bindings"]},
}]
for i, g in enumerate(mod["groups"]):
    if g["name"] in core:
        continue
    for v in g["versions"]:
        pref = v["version"] == g["preferredVersion"]["version"]
        docs.append({
            "apiVersion": "apiregistration.k8s.io/v1", "kind": "APIService",
            "metadata": {"name": f'{v["version"]}.{g["name"]}', "labels": {"uncontained.dev/module": "containers"}},
            "spec": {"group": g["name"], "version": v["version"], "service": svc, "caBundle": ca,
                     "groupPriorityMinimum": 17000 - 10 * i, "versionPriority": 30 if pref else 15},
        })
# Groups both serve: the module's resources that the core lacks (e.g.
# certificates.k8s.io/v1 podcertificaterequests) are delegated one by one.
def resources(kc, gv):
    out = json.loads(subprocess.check_output(["kubectl", "--kubeconfig", kc, "get", "--raw", "/apis/" + gv]))
    return {r["name"] for r in out["resources"] if "/" not in r["name"]}
for g in mod["groups"]:
    if g["name"] not in core:
        continue
    for v in g["versions"]:
        gv = v["groupVersion"]
        try:
            extra = sorted(resources(S + "/pki/mod-admin.kubeconfig", gv) - resources(S + "/admin.kubeconfig", gv))
        except subprocess.CalledProcessError:
            continue
        if extra:
            docs.append({
                "apiVersion": "uncontained.dev/v1alpha1", "kind": "ResourceDelegation",
                "metadata": {"name": "containers-" + gv.replace("/", "-").replace(".", "-"), "labels": {"uncontained.dev/module": "containers"}},
                "spec": {"group": g["name"], "version": v["version"], "service": svc, "caBundle": ca, "resources": extra},
            })
print("\n---\n".join(json.dumps(d) for d in docs))
PY
}

install() {
  log "install the module into the core: ResourceDelegation + APIServices"
  [ -s $S/module-registration.yaml ] || regfile
  kubectl apply -f $S/module-registration.yaml
  for _ in $(seq 1 60); do
    [ "$(kubectl get resourcedelegation containers -o jsonpath='{.status.conditions[?(@.type=="Available")].status}')" = True ] &&
      ! kubectl get apiservices -l uncontained.dev/module=containers --no-headers | grep -v ' True ' | grep -q . && break
    sleep 2
  done
  kubectl get resourcedelegations
  kubectl get apiservices -l uncontained.dev/module=containers
}

# --- the node ---------------------------------------------------------------
node() {
  log "node $NODE: containerd, kubelet, kube-proxy"
  modprobe br_netfilter overlay || true
  sysctl -qw net.bridge.bridge-nf-call-iptables=1 net.ipv4.ip_forward=1 net.ipv4.conf.all.route_localnet=1
  # Docker's FORWARD DROP policy would drop pod traffic on the bridge.
  systemctl stop docker.socket docker 2>/dev/null || true
  iptables -P FORWARD ACCEPT
  # Pods keep their addresses between nodes; only traffic leaving the pod
  # network is masqueraded.
  iptables -t nat -C POSTROUTING -s $POD_CIDR ! -d $POD_CIDR -j MASQUERADE 2>/dev/null ||
    iptables -t nat -A POSTROUTING -s $POD_CIDR ! -d $POD_CIDR -j MASQUERADE
  mkdir -p /etc/unc /etc/cni/net.d /var/lib/kubelet
  cat > /etc/unc/containerd.toml <<EOF
version = 3
root = "/var/lib/unc-containerd"
state = "/run/unc-containerd"
[grpc]
  address = "/run/unc-containerd/containerd.sock"
[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc]
  runtime_type = "io.containerd.runc.v2"
  [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]
    SystemdCgroup = true
    BinaryName = "$S/bin/runc"
EOF
  rm -f /etc/cni/net.d/*
  cat > /etc/cni/net.d/10-unc.conflist <<EOF
{"cniVersion": "1.0.0", "name": "unc", "plugins": [
  {"type": "bridge", "bridge": "cni0", "isGateway": true, "ipMasq": false, "hairpinMode": true, "mtu": $(cat $S/overlay-mtu 2>/dev/null || echo 1500),
   "ipam": {"type": "host-local", "ranges": [[{"subnet": "$NODE_CIDR"}]], "routes": [{"dst": "0.0.0.0/0"}]}},
  {"type": "portmap", "capabilities": {"portMappings": true}}]}
EOF
  unit unc-mod-containerd containerd --config /etc/unc/containerd.toml
  for _ in $(seq 1 30); do [ -S /run/unc-containerd/containerd.sock ] && break; sleep 1; done
  local resolv=/etc/resolv.conf; [ -f /run/systemd/resolve/resolv.conf ] && resolv=/run/systemd/resolve/resolv.conf
  cat > /etc/unc/kubelet.yaml <<EOF
apiVersion: kubelet.config.k8s.io/v1beta1
kind: KubeletConfiguration
authentication:
  anonymous: {enabled: false}
  webhook: {enabled: true}
  x509: {clientCAFile: $S/core/ca.crt}
authorization: {mode: Webhook}
cgroupDriver: systemd
containerRuntimeEndpoint: unix:///run/unc-containerd/containerd.sock
clusterDNS: [$DNS_IP]
clusterDomain: cluster.local
failSwapOn: false
resolvConf: $resolv
EOF
  [ -f $S/pki/kubelet-$NODE.kubeconfig ] || nodecert $NODE
  unit unc-mod-kubelet kubelet --config /etc/unc/kubelet.yaml --kubeconfig $S/pki/kubelet-$NODE.kubeconfig --node-ip $IP
  cat > /etc/unc/proxy.yaml <<EOF
apiVersion: kubeproxy.config.k8s.io/v1alpha1
kind: KubeProxyConfiguration
clientConnection: {kubeconfig: $S/pki/proxy.kubeconfig}
mode: iptables
clusterCIDR: $POD_CIDR
EOF
  unit unc-mod-proxy kube-proxy --config /etc/unc/proxy.yaml --hostname-override $NODE
  [ -f $KUBECONFIG ] || { echo "node $NODE started; no admin kubeconfig here to wait with"; return 0; }
  for _ in $(seq 1 120); do kubectl get node $NODE >/dev/null 2>&1 && break; sleep 2; done
  kubectl wait --for=condition=Ready node/$NODE --timeout=180s
  kubectl get nodes -o wide
}

# svcnet: Services and cluster DNS for a control-plane host that runs no
# node. The core and the module call admission and conversion webhooks and
# aggregated APIs by their Service (<name>.<namespace>.svc); here that name
# resolves through CoreDNS and the ClusterIP through kube-proxy.
svcnet() {
  log "svcnet: kube-proxy and cluster DNS for the control plane host"
  modprobe br_netfilter || true; modprobe nf_conntrack || true
  sysctl -qw net.ipv4.ip_forward=1
  mkdir -p /etc/unc
  cat > /etc/unc/proxy.yaml <<EOF
apiVersion: kubeproxy.config.k8s.io/v1alpha1
kind: KubeProxyConfiguration
clientConnection: {kubeconfig: $S/pki/proxy.kubeconfig}
mode: iptables
clusterCIDR: $POD_CIDR
EOF
  unit unc-mod-proxy kube-proxy --config /etc/unc/proxy.yaml --hostname-override $(hostname)
  # Connections to a ClusterIP leave with the overlay address, so that the
  # pods' replies come back through the overlay as well.
  local vx
  vx=$(ip -4 -o addr show unc-vx 2>/dev/null | awk '{print $4}' | cut -d/ -f1)
  if [ -n "$vx" ]; then ip route replace $SVC_CIDR dev unc-vx src $vx; fi
  # Names under .svc go to CoreDNS: through systemd-resolved where it
  # runs, otherwise first in resolv.conf.
  if systemctl is-active -q systemd-resolved 2>/dev/null; then
    resolvectl dns unc-vx $DNS_IP
    resolvectl domain unc-vx '~svc' '~cluster.local'
  elif [ ! -f /etc/resolv.conf.unc ]; then
    cp -L /etc/resolv.conf /etc/resolv.conf.unc
    { echo "nameserver $DNS_IP"; echo "search cluster.local"; grep -v '^search' /etc/resolv.conf.unc; } > /etc/resolv.conf.new
    rm -f /etc/resolv.conf && mv /etc/resolv.conf.new /etc/resolv.conf
  fi
}

addons() {
  log "addons: CoreDNS"
  kubectl apply -f $HERE/manifests/coredns.yaml
  kubectl -n kube-system rollout status deploy/coredns --timeout=300s
}

# --- remove the module ------------------------------------------------------
remove() {
  log "remove the module: unregister, then stop its processes"
  kubectl delete -f $S/module-registration.yaml --ignore-not-found
  if [ -f /etc/resolv.conf.unc ]; then mv /etc/resolv.conf.unc /etc/resolv.conf; fi
  resolvectl revert unc-vx 2>/dev/null || true
  for u in unc-mod-proxy unc-mod-kubelet unc-mod-scheduler unc-mod-kcm unc-mod-mirror unc-mod-apiserver unc-mod-etcd; do
    systemctl stop $u 2>/dev/null || true
  done
  # The pods' containers outlive the kubelet; the module's containerd goes
  # last and takes them with it.
  crictl --runtime-endpoint unix:///run/unc-containerd/containerd.sock rmp -fa >/dev/null 2>&1 || true
  systemctl stop unc-mod-containerd 2>/dev/null || true
  # A component that exits non-zero on SIGTERM leaves a failed unit behind.
  systemctl reset-failed 'unc-mod-*' 2>/dev/null || true
}

status() {
  systemctl list-units --no-pager --plain --no-legend 'unc-*' | awk '{print $1, $3, $4}'
}

while [ $# -gt 0 ]; do
  step=$1; shift
  # nodecert takes the rest of the arguments as node names.
  if [ "$step" = nodecert ]; then nodecert "$@"; break; fi
  "$step"
done
