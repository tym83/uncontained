# The control plane and the image driver on FreeBSD, OpenBSD, NetBSD, illumos and Plan 9

uncontained's control plane is the Kubernetes generic control plane with an
embedded etcd, so it links Kubernetes v1.37.3, etcd v3.7.0 and bbolt v1.5.0.
Upstream builds them for Linux, Windows and macOS. This page lists the
patches that make the control plane build and run on FreeBSD, OpenBSD,
NetBSD, illumos and Plan 9, and the agent's image driver on Plan 9, how they
are applied, and what was tested where.

## How the patches are applied

`go.mod` stays exactly as upstream has it. Each patched module has a
directory `ports/<module path with / as _>@<version>/` with a `MODULE` file
(`module@version`) and one patch per system or topic (`bsd-illumos.patch`,
`netbsd.patch`, `illumos.patch`, `plan9.patch`). `hack/ports.sh prepare`
copies each module from the module cache to `.ports/`, applies its patches
in name order and writes `.ports/go.work` with a `replace` for every
patched module; builds then run with `GOWORK=$PWD/.ports/go.work`:

```sh
hack/ports.sh prepare
GOWORK=$PWD/.ports/go.work CGO_ENABLED=0 GOOS=netbsd GOARCH=amd64 go build ./cmd/uncontained-apiserver
```

`hack/ports.sh diff <module>@<version> <name>` regenerates one patch from the
edited copy against the pristine module plus the module's other patches, so
every patch stays separate and can be sent upstream on its own. CI
(`.github/workflows/ci.yaml`, jobs `agent-cross` and `apiserver-port`) and the
release workflow build with the patches.

## Patches

Changed lines are added plus removed lines, without context.

| Module | Patch | Systems | Changed lines | What it does | Upstream |
|---|---|---|---|---|---|
| `k8s.io/kubernetes` v1.37.3 | `bsd-illumos.patch` | FreeBSD, OpenBSD, NetBSD, illumos | 18 | `pkg/securitycontext/util_others.go`: `possibleCPUs()` for systems other than Linux, Windows and macOS, returning nil as the macOS file does. The generic control plane links this container helper although it never uses it. | yes, a new file next to `util_darwin.go` |
| `github.com/coreos/go-systemd/v22` v22.7.0 | `netbsd.patch` | NetBSD | 4 | `daemon/sdnotify`: NetBSD gets the stub of non-Unix systems, because `golang.org/x/sys/unix` has no `CLOCK_MONOTONIC` for NetBSD. | yes; the alternative is the constant in `x/sys` |
| `k8s.io/apiserver` v0.37.3 | `illumos.patch` | illumos | 37 | `pkg/server/options`: illumos has no `SO_REUSEPORT`; `serving_illumos.go` sets `SO_REUSEADDR` and answers `--permit-port-sharing` with an error. | yes |
| `k8s.io/mount-utils` v0.37.3 | `illumos.patch` | illumos | 5 | `syscall.F_OK` does not exist on illumos; the constant 0 it stands for is named locally. | yes |
| `go.etcd.io/bbolt` v1.5.0 | `bsd-illumos.patch` | FreeBSD, illumos | 4 | Tests only: `Rlimit.Cur` is `int64` on FreeBSD, and illumos has no `RLIMIT_MEMLOCK`. | yes |
| `github.com/google/go-containerregistry` v0.22.1 | `plan9.patch` | Plan 9 | 47 | `pkg/v1/remote`: the retry predicate compares errors with `syscall.EPIPE` and `ECONNRESET`, which Plan 9 does not have; there it looks at the error strings. | yes |
| `github.com/docker/cli` v29.7.2 | `plan9.patch` | Plan 9 | 14 | `cli/config/configfile`: copying file ownership uses `syscall.Stat_t`; on Plan 9 only the mode is copied. go-containerregistry's `authn` package imports the Docker CLI configuration, so it is linked even though the agent does not use it. | yes |

The control plane on Plan 9 needs considerably more: bbolt without mmap and
flock, stubs in apimachinery, client-go, apiserver, etcd and grpc. Those
patches, where the control plane ran on 9front and the test results there
are in [portability-plan9.md](portability-plan9.md).

## The image driver on Plan 9

The agent pulls an image with go-containerregistry and unpacks its layers
itself. Two things differ on Plan 9:

- Credentials. The agent no longer reads the Docker CLI configuration:
  `pkg/agent/keychain.go` answers anonymous, or with a bearer token from
  `-registry-token-file` (lines `<registry> <token>`, or a single token for
  every registry). The Docker CLI package is still linked through
  go-containerregistry's `authn` package, hence its small patch above.
- Links. Plan 9 has no symbolic or hard links, so a link in a layer becomes
  a copy of its target once all layers are unpacked
  (`pkg/agent/imagelinks.go`; whiteouts in later layers remove pending
  links as well). A bind in the process's namespace would avoid the copies,
  but the binds would have to be set up again in every process the agent
  starts and cannot point at a directory that a later layer replaces;
  copies keep the rootfs self-contained. File ownership in layers is
  ignored, because on Plan 9 it is a user name the file server assigns.

## Where it ran

The stand is a set of VMs in a Cozystack tenant: FreeBSD 15.0, OpenBSD 8.0,
NetBSD 10.1, OmniOS r151060 (illumos), each with 2 CPUs and 4 to 8 GiB, plus
a Debian 13 VM that builds. On each of the four systems
`uncontained-apiserver --data-dir /var/unc/data --embedded-etcd-dir /var/unc/etcd`
started, created its certificates and etcd, answered `readyz` and accepted
an agent on the same machine; the control plane on FreeBSD then took agents
from OpenBSD, NetBSD, illumos and Linux, and a Program ran on all five
(cast [`11-apiserver-everywhere`](casts/11-apiserver-everywhere.gif)).

## Tests of the storage layer

The tests of bbolt, of etcd's `client/pkg/fileutil` (file locks,
preallocation, purge) and of etcd's write-ahead log (`server/storage/wal`)
were cross-compiled with `go test -c` and run on the VMs with `-test.short`.

| System | bbolt (pass / fail / skip) | fileutil | wal |
|---|---|---|---|
| FreeBSD 15.0 | 188 / 0 / 43 | 15 / 0 / 1 | 82 / 0 / 0 |
| OpenBSD 8.0 | 188 / 0 / 43 | 15 / 0 / 1 | 82 / 0 / 0 |
| NetBSD 10.1 | 188 / 0 / 43 | 15 / 0 / 1 | 82 / 0 / 0 |
| OmniOS r151060 | 186 / 0 / 42 | 13 / 2 / 1 | 80 / 2 / 0 |

Counts include subtests. What failed, and why:

- FreeBSD, bbolt `TestDB_Open_InitialMmapSize/with_concurrent_read_transaction`
  failed in one of three runs and passed in the other two: it measures how
  long a commit waits for a reader on a 1 GiB database and has a time
  limit, which the stand's replicated disk sometimes exceeds.
- illumos, fileutil `TestLockAndUnlock` and `TestPurgeFileHoldingLockFile`:
  etcd locks files with `fcntl(F_SETLK)` on illumos
  (`lock_solaris.go`), and POSIX record locks belong to the process, so a
  second lock taken by the same process succeeds where the test expects
  "file already locked". Between processes, which is what etcd relies on
  to keep a second etcd away from its data directory, the lock works.
- illumos, wal `TestFilePipelineFailPreallocate` and
  `TestCreateFailFromNoSpaceLeft`: on systems other than Linux and macOS
  etcd preallocates by extending the file with `ftruncate`, and on ZFS that
  creates a sparse file of any size, so the expected "no space left on
  device" never comes. A full disk shows up later, on write.
- The first runs on OpenBSD and OmniOS with 4 GiB ran out of memory in
  bbolt tests that map 1 GiB and more (illumos reserves swap for every
  mapping, and `/tmp` there lives in memory); with 8 GiB and `TMPDIR=/var/tmp`
  they pass.
