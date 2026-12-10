# Plan 9: the control plane on 9front

This section describes how `uncontained-apiserver`, the Kubernetes generic
control plane of KEP-4080 with an embedded etcd v3.7 (bbolt v1.5.0) and the
uncontained controllers, is built for `plan9/amd64` and run on 9front. The
work stays in patches under `ports/`, applied by `hack/ports.sh`, so that
`go.mod` keeps the upstream versions and each Plan 9 change can be offered
upstream on its own.

## What runs

The binary builds with

```sh
hack/ports.sh prepare
GOWORK=$PWD/.ports/go.work CGO_ENABLED=0 GOOS=plan9 GOARCH=amd64 \
  go build ./cmd/uncontained-apiserver
```

and runs on 9front 11952 (amd64, hjfs on the root disk, 2 CPUs, 4 GiB) in a
KubeVirt VM. Started as

```rc
ip/ipconfig -g 0.0.0.0 loopback /dev/null 127.1
uncontained-apiserver --data-dir /usr/glenda/unc/core \
  --embedded-etcd-dir /usr/glenda/unc/etcd \
  --bind-address $ip --advertise-address $ip --tls-san $ip
```

it creates its certificates, tokens and `admin.kubeconfig`, starts the
embedded etcd, installs the uncontained CRDs and serves the API on port 6443.
From the Linux build VM, `kubectl` (v1.37.3) reports `Server Version:
v1.37.3`, `/readyz` answers `ok`, and `kubectl api-resources` lists the
generic resources plus `machines`, `programs`, `runs` and
`resourcedelegations`. A Machine and a Program can be created and read back,
and `kubectl get runs -w` streams the phases of the Runs while they change.

Two agents joined this control plane with `kubectl uncontained join`: the
Linux agent on the build VM (Debian 13) and the Plan 9 agent on the same
9front VM. The `hello` example ran on both and its output was read back with
`kubectl uncontained output`. The agent's image driver also pulled the
`plan9/amd64` variant of the multi-OS image `ghcr.io/tym83/unc-hello` from
ghcr.io and ran it as a native Plan 9 process, which answered HTTP requests
from Linux on port 8080.

The recording is `docs/casts/p-02-plan9-control-plane.{cast,gif,txt}`;
`docs/casts/p-02-plan9-control-plane-9front.png` is the 9front screen with the
apiserver's processes (`ps | grep uncontained`), the etcd database file and
the connections on port 6443.

### What the 9front machine needs

- **A loopback address.** 9front does not configure `127.0.0.1` by default;
  the embedded etcd listens there and fails with `listen tcp
  127.0.0.1:2380: announce tcp 127.0.0.1:2380: not a local IP address`.
  `ip/ipconfig -g 0.0.0.0 loopback /dev/null 127.1` adds it.
- **CA certificates for image pulls.** The 9front 11952 image has no
  `/sys/lib/tls/ca.pem`, which Go's `crypto/x509` reads on Plan 9. The first
  pull from ghcr.io failed with `tls: failed to verify certificate: x509:
  failed to load system roots and no roots provided; open
  /sys/lib/tls/ca.pem: file does not exist`. Copying a PEM bundle there (we
  used Debian's `ca-certificates.crt`) and restarting the agent fixed it;
  Go loads the roots once per process.
- **Memory.** The apiserver with etcd uses about 280 MB on an idle control
  plane. bbolt's mapping is ordinary heap memory on Plan 9 (see below).

## Patched modules

Sizes are the changed lines that `hack/ports.sh diff` reports, counting the
licence headers of new files. Every patch is named `plan9.patch` and applies
on top of the module's other patches.

| Module | Lines | What the patch does | Upstream |
|---|---|---|---|
| `go.etcd.io/bbolt` v1.5.0 | 180 | `bolt_plan9.go`: mmap emulated by a heap buffer, lock by an exclusive-use file, `fdatasync` as `File.Sync`; `mlock_plan9.go` returns an error; `mlock_unix.go` and `unix_test.go` exclude plan9 | yes; the design is below |
| `go.etcd.io/etcd/client/pkg/v3` v3.7.0 | 123 | `fileutil/lock_plan9.go` rewritten: upstream calls `os.Open` with three arguments and does not compile, and it chmods files before they exist; `fileutil/preallocate_plan9.go` extends files by writing zeros; `transport/sockopt_plan9.go` refuses port and address reuse as on Windows | yes, the lock file is an upstream build fix |
| `go.etcd.io/etcd/server/v3` v3.7.0 | 24 | `storage/backend/config_plan9.go`: initial mmap size 0 instead of 10 GiB, because the mapping is real memory on Plan 9 | yes |
| `google.golang.org/grpc` v1.82.1 | 64 | `clientconn_errno.go` and `clientconn_errno_plan9.go` hold the errno values that `disconnectErrorString` compares; on Plan 9 any `syscall.ErrorString` is a socket error | yes |
| `k8s.io/apimachinery` v0.37.3 | 80 | `IsConnectionReset` and `IsConnectionRefused` call per-OS helpers; on Plan 9 they match the error text | yes (staging) |
| `k8s.io/client-go` v0.37.3 | 8 | the discovery memory cache uses the apimachinery helpers instead of comparing `syscall.Errno` itself | yes (staging), and it is a cleanup on every OS |
| `k8s.io/apiserver` v0.37.3 | 30 | `serving_plan9.go`: port and address sharing are refused, as on Windows | yes (staging) |
| `k8s.io/kubernetes` v1.37.3 | 44 | `pkg/probe/dialer_plan9.go` (no `SO_LINGER`), `pkg/routes/const_plan9.go` (`ENAMETOOLONG` is a variable on Plan 9) | yes |
| `k8s.io/mount-utils` v0.37.3 | 45 | `mount_helper_plan9.go`: `PathExists`, `IsCorruptedMnt` and `isMountPointMatch` without errno; mounting stays unsupported | yes (staging) |
| `k8s.io/utils` (2026-06-26) | 9 | `ExitErrorWrapper.ExitStatus` uses `ExitCode()`, which returns the same value on Unix and also works where `Sys()` is a `*syscall.Waitmsg` | yes |
| `github.com/moby/term` v0.5.2 | 70 | `term_plan9.go`: no descriptor is a terminal, terminal operations return an error | yes |
| `github.com/coreos/go-systemd/v22` v22.7.0 | 35 | `journal_plan9.go`: the journal is disabled, as on Windows | yes |

The agent's own Plan 9 patches (`docker/cli`, `go-containerregistry`) come
from the port of the image driver. On 9front the `go-containerregistry`
patch showed one bug: its Plan 9 `isConnectionReset` called `err.Error()` on
the nil error that the retry predicate is also given, so every image pull
ended in a nil pointer panic. It now returns false for nil.

Everything the apiserver links compiles for plan9 with these patches; the
other modules in its dependency graph needed no change.

## bbolt on Plan 9

bbolt maps the database file read-only and shared, reads pages through the
mapping, and writes pages with `pwrite`. Plan 9 has no `mmap`, no `flock`
and no `fsync` system call, so `bolt_plan9.go` provides the three with
ordinary file I/O.

**The mapping.** `mmap(db, sz)` allocates a heap buffer of `sz` bytes and
fills it from the file. Every write bbolt makes to the file goes through
`db.ops.writeAt`: page writes and meta writes in `tx.go`, and the first meta
pages in `db.init`. On the first mapping the function wraps `db.ops.writeAt`
so that each successful write is also copied into the buffer. Readers
therefore see the same bytes as through a `MAP_SHARED` mapping, with the same
guarantees: bbolt never rewrites a page that an open read transaction can
see, and meta pages carry a checksum. A remap, which bbolt does when the
database grows, reads the file again. Writes past the end of the buffer are
not mirrored; they become visible at the next remap, which bbolt performs
before it reads pages beyond the mapped size. No field is added to `DB`; the
per-database state lives in a `sync.Map` and is dropped when the database is
closed.

The cost is memory. The process holds the whole mapped size in its heap,
which is the database size rounded up by bbolt's growth steps (doubling up
to 1 GiB, then 1 GiB at a time). For the control plane in this demo the
database is 1 MiB. `InitialMmapSize` becomes allocated memory as well, which
is why the etcd patch asks for an initial size of 0 instead of etcd's
default of 10 GiB. A read transaction no longer keeps a writer from growing
the database the way a large initial mapping does on Unix, because the
mapping starts small and must be remapped, and a remap waits for read
transactions to finish.

**The lock.** A file with the exclusive-use bit (`DMEXCL`,
`os.ModeExclusive`) can be open by one client at a time; further opens fail
until it is closed (open(5)). bbolt creates `<db>.lock` with that bit and
keeps it open while the database is open. A separate file is used so that
the database file itself stays readable by `Tx.WriteTo` and `Tx.CopyFile`,
which open it a second time. The lock disappears when the file is closed,
including when the process dies and the kernel clunks its fids; a
`<db>.lock` file left on disk holds no lock. An open refused because of the
bit is retried until `Options.Timeout`, like `flock` on Unix. Plan 9 has no
shared locks, so a read-only database takes no lock.

The file server enforces the bit. cwfs, gefs and ramfs do (`file is locked`
in ramfs and gefs); hjfs, the file server of the 9front 11952 image used
here, stores the bit but lets a second client open the file. On hjfs the
lock therefore does not keep two writers apart. etcd's `fileutil` locks use
the same bit and have the same limit.

**fdatasync.** `os.File.Sync` on Plan 9 is a `wstat` with a null `Dir`, the
request in stat(5) that asks the file server to commit the file to stable
storage. Plan 9 file servers already treat a write as done when the write
returns, so this is the strongest request available, and it is cheap.

**mlock.** Plan 9 cannot pin memory; `Options.Mlock` returns an error
instead of being ignored.

## etcd on Plan 9

etcd needed three changes beyond bbolt. `fileutil/lock_plan9.go` exists
upstream but does not compile (`os.Open` takes one argument) and would not
work if it did: it chmods the path before opening it, and the WAL locks
files it is creating, so the first boot failed with `failed to create WAL
... chmod .../wal.tmp/0000000000000000-0000000000000000.wal: stat ...: file
does not exist`. The rewrite sets the bit on an existing file and creates a
new file with it. `os.Chmod` on Plan 9 nests the stat error in a second
`PathError`, which `os.IsNotExist` does not see through, so the check uses
`errors.Is(err, fs.ErrNotExist)`.

Preallocation needed a Plan 9 variant because of hjfs. `ZeroToEnd`, which
the WAL uses to clear the tail of a segment, shortens the file and extends
it again; hjfs keeps the old contents of the last block when a file is
shortened, so the cut-off bytes came back (`TestZeroToEnd`: `expected b[0]
= 0, got 12`). On Plan 9 `Preallocate` now writes the zeros, which also
allocates the blocks as Preallocate intends. `Fsync` takes etcd's generic
path, `File.Sync`. The backend asks for an initial
mapping of 0 bytes, as described above. etcd logs one warning at start,
`failed to get file descriptor usage ... cannot get FDUsage on plan9`, which
only disables a metric.

## Network errors without errno

Plan 9 reports errors as strings; the `syscall` package returns them as
`syscall.ErrorString` and has no `Errno` type, no `ECONNRESET` and no
`ECONNREFUSED`. grpc, apimachinery and client-go compare errno values to
decide whether a connection error is transient. The patches move those
comparisons into per-OS files. On Plan 9 they match text: the TCP stack
(`/sys/src/9/ip/tcp.c`) closes a conversation with `connection refused` both
when a connect is refused and when an established connection receives a
reset, so `IsConnectionReset` and `IsConnectionRefused` both match it. All
callers treat the two conditions alike, as transient.

## Tests on 9front

Test binaries were built on Linux with `GOOS=plan9 go test -c` and run on
the 9front VM from `/usr/glenda/unc/t`, with `/tmp` on hjfs.

**bbolt** (`bbolt.test -test.v -test.short`): of 197 top-level tests and
examples, 154 passed, 42 were skipped and 1 failed; all 27 subtests that ran
passed. The skips are the tests that bbolt itself skips in short mode
(26 simulation tests, the large bucket and concurrency tests, one test
marked pending). Two tests were run separately because they cannot share a
run with the others:

- `TestDB_Open_InitialMmapSize` was excluded with `-test.skip`. Its first
  case expects a writer not to block behind a long read transaction, which
  only a large initial mapping allows, and fails with `db_test.go:530:
  unexpected that the writer is blocked for a long time`. Its second case
  maps 1 GiB; with the apiserver running on the 4 GiB VM the kernel killed
  the test (`bbolt.test: Killed: Insufficient physical memory`).
- `TestDB_Concurrent_WriteTo_and_ConsistentRead` failed in two of three
  runs (one in the full run, one alone) and passed once. It copies the database with
  `Tx.CopyFile` from read transactions while a writer commits, then checks
  each copy; on 9front some copies fail the check with `page N: unreachable
  unfreed`, and the checker ends the test binary with `os.Exit`. The same
  test passes on Linux with the same patches. The copy reads pages through
  `db.file.ReadAt`, not through the emulated mapping, while the writer
  writes through the same file descriptor, so the most likely cause is how
  hjfs serves a read concurrent with a write on the same file; this has not
  been confirmed on another file server yet.

The one failure in the main run is `TestTx_Check_CorruptPage` (`"0" is not
greater than "0"`). The test corrupts a page by writing to the database
file through a second descriptor while the database is open, and expects
the open database to see the damage. With a real shared mapping it does;
the heap buffer only sees writes that bbolt makes itself, so the corruption
stays invisible until the next remap. This is the one behaviour the
emulation gives up: writes to the file from outside the DB are not
reflected in the mapping.

**etcd fileutil** (`fileutil.test -test.v`): 15 of 16 tests passed. The
failure is `TestDirEmpty` (`expected DirEmpty false, got true`) on its last
assertion, which calls `DirEmpty` on a regular file: reading a regular file
as a directory on Plan 9 returns no entries and no error, so the file
counts as an empty directory. etcd only calls `DirEmpty` on directories.
Before the preallocation change `TestZeroToEnd` failed as well.

## What does not work

- On the stock 9front image the `DMEXCL` locks of bbolt and etcd are not
  enforced, because hjfs ignores the bit; they need cwfs, gefs or ramfs.
- A bbolt database copied with `Tx.CopyFile` while a writer commits can fail
  the consistency check on hjfs (`page N: unreachable unfreed`), as
  described above. The control plane does not copy its database, but etcd's
  snapshot API (`etcdctl snapshot save`) does.
- The emulated mapping does not see writes made to the database file from
  outside bbolt (`TestTx_Check_CorruptPage`).
- A large `InitialMmapSize` costs that much memory, and a read transaction
  can delay a writer that has to grow the mapping
  (`TestDB_Open_InitialMmapSize`).
- Terminal operations from `moby/term` report errors; nothing in the
  apiserver needs them.
- Port and address sharing (`--permit-port-sharing`,
  `--permit-address-sharing`) are refused.
- Agents on the FreeBSD, OpenBSD and OmniOS VMs of the stand were not joined
  to the Plan 9 control plane in this run; only the Linux build VM and the
  9front VM itself were.
