#!/bin/sh
# Runs as root on the stand's Debian control-plane VM (unc-img-cp), from a
# copy of the repository in /root/src:
#   img-cp.sh build     Go, then the apiserver, the kubectl plugin, unc and
#                       the agent for every VM system (GOFLAGS=-p=2)
#   img-cp.sh start     file server :8080, control plane :6443 (with the
#                       GitHub OIDC config of hack/stand/cp.yaml), and a
#                       Cloudflare quick tunnel; prints the tunnel URL
#   img-cp.sh join <machine>   a join token for a machine
set -eu
export PATH=/usr/local/go/bin:/root/go/bin:$PATH GOFLAGS=-p=2 HOME=/root
SRC=/root/src OUT=/root/out D=/var/lib/unc
IP=$(hostname -I | awk '{print $1}')

build() {
  apt-get update -qq && apt-get install -y -qq git curl ca-certificates python3 jq redis-tools asciinema >/dev/null
  if ! go version 2>/dev/null | grep -q go1.26; then
    curl -fsSL https://go.dev/dl/go1.26.0.linux-amd64.tar.gz | tar -xz -C /usr/local
  fi
  [ -x /usr/local/bin/kubectl ] || { curl -fsSLo /usr/local/bin/kubectl https://dl.k8s.io/release/v1.34.2/bin/linux/amd64/kubectl && chmod +x /usr/local/bin/kubectl; }
  mkdir -p $OUT/files/agents
  cd $SRC
  v=-X=k8s.io/component-base/version; kv=$(go list -m -f '{{.Version}}' k8s.io/kubernetes)
  ld="$v.gitVersion=$kv $v.gitMajor=1 $v.gitMinor=$(echo $kv | cut -d. -f2) $v.gitTreeState=clean -X github.com/tym83/uncontained/pkg/agent.Version=${VERSION:-img-dev}"
  nice go build -trimpath -ldflags "$ld" -o $OUT/ ./cmd/uncontained-apiserver ./cmd/kubectl-uncontained
  for os in linux freebsd openbsd netbsd illumos; do
    CGO_ENABLED=0 GOOS=$os GOARCH=amd64 nice go build -trimpath -ldflags "-s -w $ld" -o $OUT/files/agents/uncontained-agent-$os-amd64 ./cmd/uncontained-agent
  done
  (cd tools && for os in linux freebsd openbsd netbsd illumos; do
    CGO_ENABLED=0 GOOS=$os GOARCH=amd64 nice go build -trimpath -ldflags "-s -w" -o $OUT/files/unc-$os-amd64 ./cmd/unc
  done)
  ls -la $OUT $OUT/files $OUT/files/agents
}

start() {
  mkdir -p $D /etc/unc
  sed -n '/auth.yaml: |/,/^---/p' $SRC/hack/stand/cp.yaml | sed '1d;$d' | sed 's/^    //' > /etc/unc/auth.yaml
  systemctl stop unc-files unc-cp unc-tunnel 2>/dev/null || true
  systemd-run --unit unc-files --working-directory $OUT/files python3 -m http.server 8080
  systemd-run --unit unc-cp $OUT/uncontained-apiserver --data-dir $D/pki --embedded-etcd-dir $D/etcd \
    --tls-san unc-img-cp,$IP --machine-grace 20s --service-account-max-token-expiration=8760h \
    --authentication-config /etc/unc/auth.yaml
  if [ ! -x /usr/local/bin/cloudflared ]; then
    curl -fsSLo /usr/local/bin/cloudflared https://github.com/cloudflare/cloudflared/releases/download/2025.11.1/cloudflared-linux-amd64
    chmod +x /usr/local/bin/cloudflared
  fi
  systemd-run --unit unc-tunnel cloudflared tunnel --no-autoupdate --url https://localhost:6443 --no-tls-verify
  until [ -f $D/pki/admin.kubeconfig ]; do sleep 2; done
  cp $D/pki/ca.crt $OUT/files/ca.crt
  until url=$(journalctl -u unc-tunnel --no-pager | grep -o 'https://[a-z0-9-]*\.trycloudflare\.com' | tail -1) && [ -n "$url" ]; do sleep 2; done
  echo "$url" > $D/tunnel-url
  # GitHub runners of the stand-agent workflow join as gh-windows and
  # gh-macos with their OIDC identity (docs/github-oidc.md)
  for m in gh-windows gh-macos; do
    until KUBECONFIG=$D/pki/admin.kubeconfig $OUT/kubectl-uncontained join $m \
      --bind-user github:tym83/uncontained:stand-agent --token-only >/dev/null 2>&1; do sleep 2; done
  done
  echo "control plane https://$IP:6443, tunnel $url"
}

case ${1:?build|start|join} in
  build) build ;;
  start) start ;;
  join) KUBECONFIG=$D/pki/admin.kubeconfig $OUT/kubectl-uncontained join "$2" --token-only ;;
esac
