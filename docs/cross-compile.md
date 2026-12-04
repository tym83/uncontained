# Which operating systems the binaries build for

Built with Go 1.26 and `CGO_ENABLED=0` in CI (`.github/workflows/ci.yaml`).

## Agent

The agent uses the standard library, wazero and, for its image driver,
go-containerregistry. It builds for every target; on Plan 9 the image driver
needs two small patches of dependencies, applied by `hack/ports.sh` (see
[portability.md](portability.md)).

| Target | Builds |
|---|---|
| linux/amd64, linux/arm64 | yes |
| windows/amd64 | yes |
| darwin/arm64 | yes |
| freebsd/amd64, openbsd/amd64, netbsd/amd64 | yes |
| illumos/amd64 | yes |
| android/arm64 | yes (the APK uses a cgo build for the bionic DNS resolver) |
| plan9/amd64, plan9/386 | yes |
| js/wasm | yes (browser tab, wasm capability only) |

client-go would not: `k8s.io/apimachinery/pkg/util/net` fails on Plan 9
with `undefined: syscall.Errno`, which is why the agent talks to the API
with `net/http` and `encoding/json`.

## Apiserver

The apiserver links Kubernetes v1.37.3 and etcd v3.7.0. The table shows
the build with the published modules; errors are the first lines of
`go build`, paths shortened (CI run 47188792315). With the patches of
`ports/` (`hack/ports.sh`), the control plane builds and runs on FreeBSD,
OpenBSD, NetBSD and illumos as well: see [portability.md](portability.md)
for the patches, where it ran and the test results.

| Target | Result | First errors |
|---|---|---|
| linux/amd64, linux/arm64 | builds | |
| windows/amd64 | builds | |
| darwin/arm64 | builds | |
| android/arm64 | builds | |
| freebsd/amd64 | fails | `k8s.io/kubernetes@v1.37.3/pkg/securitycontext/util.go:212:23: undefined: possibleCPUs` |
| openbsd/amd64 | fails | `k8s.io/kubernetes@v1.37.3/pkg/securitycontext/util.go:212:23: undefined: possibleCPUs` |
| netbsd/amd64 | fails | `github.com/coreos/go-systemd/v22@v22.7.0/daemon/sdnotify_unix.go:31:35: undefined: unix.CLOCK_MONOTONIC`; `pkg/securitycontext/util.go:212:23: undefined: possibleCPUs` |
| illumos/amd64 | fails | `k8s.io/apiserver@v0.37.3/pkg/server/options/serving_unix.go:31:69: undefined: unix.SO_REUSEPORT`; `possibleCPUs`; `k8s.io/mount-utils@v0.37.3/mount_helper_unix.go:194:38: undefined: syscall.F_OK` |
| plan9/amd64 | fails | `go.etcd.io/bbolt@v1.5.0/db.go:253:11: undefined: flock`, `undefined: mmap`, `undefined: munmap`, `undefined: fdatasync` |
| js/wasm | fails | `go.etcd.io/bbolt@v1.5.0/internal/common/unsafe.go:26:12: undefined array length MaxAllocSize`; `go-systemd journal_unix.go: undefined: syscall.UnixRights`; `etcd fileutil/lock_flock.go: undefined: syscall.Flock` |

On FreeBSD and OpenBSD the only obstacle is one function in
`pkg/securitycontext`, defined for Linux and Windows only: the generic
control plane still links the container domain's helpers.
