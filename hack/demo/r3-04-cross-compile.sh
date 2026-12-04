# Cast r3-04-cross-compile: cross-compiling the agent and the apiserver (run in a build pod).
. "$(dirname "$0")/lib.sh"
B=${BUILD:-"kubectl --context admin@workshop -n tenant-physis exec unc-build --"}
say "the agent: standard library and wazero only"
p "$B sh -c 'cd /work/repo && for t in linux/amd64 linux/arm64 windows/amd64 darwin/arm64 freebsd/amd64 openbsd/amd64 netbsd/amd64 illumos/amd64 android/arm64 plan9/amd64 plan9/386 js/wasm; do printf \"%-15s \" \$t; GOOS=\${t%/*} GOARCH=\${t#*/} CGO_ENABLED=0 go build -o /dev/null ./cmd/uncontained-agent && echo ok; done'"
say "the apiserver: Kubernetes v1.37.3 and etcd v3.7.0"
p "$B sh -c 'cd /work/repo && for t in linux/amd64 darwin/arm64 windows/amd64 freebsd/amd64 illumos/amd64 plan9/amd64; do printf \"%-15s \" \$t; GOOS=\${t%/*} GOARCH=\${t#*/} CGO_ENABLED=0 go build -o /dev/null ./cmd/uncontained-apiserver 2>/tmp/e && echo ok || grep -m1 -o \"[a-z0-9_]*\\.go:[0-9]*:[0-9]*: .*\" /tmp/e; done'"
