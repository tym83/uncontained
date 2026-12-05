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
| `go.etcd.io/etcd/client/pkg/v3` v3.7.0 | `solaris-ofd-lock.patch` | illumos | 93 | `fileutil/lock_solaris.go`: open file description locks (`F_OFD_SETLK`, `F_OFD_SETLKW`), which belong to the open file as on Linux, with POSIX record locks as the fallback where the system rejects them; a test. | ready, see below |
| `go.etcd.io/etcd/client/pkg/v3` v3.7.0 | `statvfs-prealloc.patch` | illumos, FreeBSD, OpenBSD, NetBSD | 180 | `fileutil/preallocate_unsupported.go`: before extending a file with `ftruncate`, compare the growth with the free space from `statvfs`/`statfs` and return `ENOSPC` early; a test. | ready, see below |
| `go.etcd.io/bbolt` v1.5.0 | `bsd-illumos.patch` | FreeBSD, illumos | 4 | Tests only: `Rlimit.Cur` is `int64` on FreeBSD, and illumos has no `RLIMIT_MEMLOCK`. | yes |
| `github.com/google/go-containerregistry` v0.22.1 | `plan9.patch` | Plan 9 | 50 | `pkg/v1/remote`: the retry predicate compares errors with `syscall.EPIPE` and `ECONNRESET`, which Plan 9 does not have; there it looks at the error strings. | yes |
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
(cast [`p-01-apiserver-everywhere`](casts/p-01-apiserver-everywhere.gif)).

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
- illumos, fileutil `TestLockAndUnlock` and `TestPurgeFileHoldingLockFile`
  (before the etcd patches): etcd locked files with `fcntl(F_SETLK)` on
  illumos, and POSIX record locks belong to the process, so a second lock
  taken by the same process succeeded where the test expects "file already
  locked". Fixed by `solaris-ofd-lock.patch`.
- illumos, wal `TestFilePipelineFailPreallocate` and
  `TestCreateFailFromNoSpaceLeft` (before the etcd patches): on systems
  other than Linux and macOS etcd preallocates by extending the file with
  `ftruncate`, and on ZFS that creates a sparse file of any size, so the
  expected "no space left on device" never came. Fixed by
  `statvfs-prealloc.patch`.
- The first runs on OpenBSD and OmniOS with 4 GiB ran out of memory in
  bbolt tests that map 1 GiB and more (illumos reserves swap for every
  mapping, and `/tmp` there lives in memory); with 8 GiB and `TMPDIR=/var/tmp`
  they pass.

### After the etcd patches

fileutil and wal again, with `solaris-ofd-lock.patch` and
`statvfs-prealloc.patch`, as an unprivileged user except on FreeBSD (so the test that skips
as root runs too). fileutil has two more tests than before: one per patch.

| System | fileutil before | fileutil after | wal before | wal after |
|---|---|---|---|---|
| OmniOS r151060 | 13 / 2 / 1 | 18 / 0 / 0 | 80 / 2 / 0 | 82 / 0 / 0 |
| FreeBSD 15.0 | 15 / 0 / 1 | 16 / 0 / 1 (as root) | 82 / 0 / 0 | 82 / 0 / 0 |
| OpenBSD 8.0 | 15 / 0 / 1 | 17 / 0 / 0 | 82 / 0 / 0 | 82 / 0 / 0 |
| NetBSD 10.1 | 15 / 0 / 1 | 17 / 0 / 0 | 82 / 0 / 0 | 82 / 0 / 0 |

## Proposed changes to etcd

Both patches are also written against etcd `main` as separate commits
with a test each, in the branches
[`tym83/etcd:fileutil-ofd-lock`](https://github.com/tym83/etcd/tree/fileutil-ofd-lock)
and
[`tym83/etcd:fileutil-prealloc-enospc`](https://github.com/tym83/etcd/tree/fileutil-prealloc-enospc).
No pull request has been opened upstream; these are the drafts.

### Draft 1: client/pkg/fileutil: use open file description locks on illumos

> `lock_solaris.go` takes POSIX record locks with `F_SETLK`/`F_SETLKW`.
> Such locks belong to the process, not to the open file, so a process can
> lock the same file twice: a second `TryLockFile` on a locked file returns
> success instead of `ErrLocked`. `TestLockAndUnlock` and
> `TestPurgeFileHoldingLockFile` fail on illumos for this reason.
>
> illumos has had open file description locks (`F_OFD_SETLK`,
> `F_OFD_SETLKW`) since 2015; `golang.org/x/sys/unix` defines them for
> solaris/illumos. They behave like the OFD locks `lock_linux.go` already
> uses: the lock belongs to the open file, and a second open of the same
> file conflicts even in the same process. This change uses them and falls
> back to `F_SETLK`/`F_SETLKW` when the system rejects the command with
> `EINVAL` (Oracle Solaris, older illumos). `EAGAIN` and `EACCES`, both of
> which `fcntl` may return for a conflicting lock, map to `ErrLocked`.
>
> Tested on OmniOS r151060: `client/pkg/fileutil` passes completely
> (previously 2 failures), including the new
> `TestLockFileTwiceInOneProcess`. Linux, macOS, Windows and the BSDs are
> not affected (`//go:build solaris`).

### Draft 2: client/pkg/fileutil: fail preallocation early when the disk is full

> On systems without `fallocate`, `Preallocate(f, size, true)` extends the
> file with `ftruncate`. That allocates no blocks: on ZFS and most other
> file systems the result is a sparse file, so a WAL segment is
> "preallocated" on a full disk and the error appears only on a later
> write. `TestCreateFailFromNoSpaceLeft` and
> `TestFilePipelineFailPreallocate` in `server/storage/wal` fail on illumos
> for this reason.
>
> This change compares the requested growth with the space available to
> unprivileged users (`statvfs` on illumos/Solaris and NetBSD, `statfs` on
> FreeBSD and OpenBSD) and returns an error wrapping `ENOSPC` before
> extending the file, as `fallocate` does on Linux. Where the free space is
> unknown, behaviour is unchanged. The new
> `TestPreallocateExtendNoSpace` checks the error and that the file was
> not extended.
>
> Tested on OmniOS r151060 (`server/storage/wal` 82/82, previously 2
> failures), FreeBSD 15.0, OpenBSD 8.0 and NetBSD 10.1.
