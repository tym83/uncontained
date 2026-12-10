# Portability matrix: the same images on nine operating systems

uncontained runs a container image as an ordinary process of the machine's
own operating system, so the question for every image is which systems it
actually works on. This page answers it for eight images and nine systems,
measured on 2026-12-04. An image counts as working only when the program does
its job: Redis answers `PING` and returns the key it was given, nginx and Caddy
serve a page that is fetched over HTTP, and Python, Node and busybox print the
result of a script. A process that merely starts does not count.

## How each image runs

An image reaches a machine in one of four ways, and each cell of the table
names the one that was used.

- **native**: the image has a variant built for this operating system, and the
  agent runs it as a process. unc-hello and Caddy are Go programs compiled for
  every system; py-hello carries a CPython for each system.
- **interpreter**: `unc convert` replaced the Linux interpreter of a Docker Hub
  image with a portable build for the target (python-build-standalone,
  nodejs.org) and kept the application files of the image.
- **blink**: `unc convert` packed the whole Linux root file system with
  [blink](https://github.com/jart/blink), an x86-64 Linux emulator that runs
  as an ordinary process; the program inside is the original binary from
  Docker Hub.
- **chroot**: on Linux the agent runs the original image under `chroot` with
  `/dev`, `/proc` and the volume mounted, which is the Docker image unchanged.
- **loader**: on Android, which has the Linux kernel but no glibc and no
  `chroot` for an unprivileged process, the Linux variant runs as a process
  started through the glibc loader of the image itself, with the image's
  libraries.

Android has two columns, because the agent can run there in two ways. In
`adb shell` it runs as the shell user, which a developer gets over USB or
Wireless debugging. In the app (the APK, see [android.md](android.md)) it
runs as the app's own user, which is how it runs on a phone that has only
joined a control plane, and the programs it starts inherit the app's
SELinux domain and seccomp filter.

## The matrix

| image | Linux (Debian 13) | FreeBSD 15.0 | OpenBSD 8.0 | NetBSD 10.1 | illumos (OmniOS r151060) | 9front | macOS 26 (arm64) | Windows Server 2022 | Android 14, adb shell (emulator) | Android 14, app (emulator) |
|---|---|---|---|---|---|---|---|---|---|---|
| unc-hello (Go) | chroot | native | native | native | native | native | native | native | native | native |
| Caddy (Go) | chroot | native | native | native | native | variant built, not run | native | native | native | native |
| py-hello (Python) | chroot | native | native | native | native | impossible (1) | native | native | loader | fails (9) |
| redis | chroot | blink | blink | fails (2) | blink | impossible (3) | fails (4) | fails (5) | impossible (6) | impossible (6) |
| nginx | chroot | blink (7) | blink (7) | fails (2) | blink (7) | impossible (3) | fails (4) | fails (5) | impossible (6) | impossible (6) |
| python:3.13-slim | chroot | blink | blink | blink | blink | impossible (3) | interpreter | interpreter | loader | fails (9) |
| node | chroot | fails (8) | fails (8) | fails (8) | fails (8) | impossible (3) | interpreter | interpreter | impossible (6) | impossible (6) |
| busybox | chroot | blink | blink | blink | blink | impossible (3) | blink | fails (5) | loader | fails (9) |

Linux, FreeBSD, OpenBSD and illumos are virtual machines of the stand in the
workshop cluster, each running the agent; the checks went through Programs, so
the controller placed each image and the agent pulled the variant for its own
system ([`hack/stand/img-matrix.sh`](../hack/stand/img-matrix.sh)). macOS,
Windows, NetBSD and Android in `adb shell` run in GitHub Actions, where the
same checks run
through `unc image run`
([`images/scripts/matrix.sh`](../images/scripts/matrix.sh), jobs `matrix`,
`matrix-netbsd` and `matrix-android` of
[`convert.yaml`](../.github/workflows/convert.yaml)). A NetBSD guest on the
stand's replicated storage was paused by I/O errors under write load twice, on
two different nodes, so NetBSD runs in a VM on the runner instead.
The app column comes from the `images` job of
[`android.yaml`](../.github/workflows/android.yaml), which installs the APK,
joins the emulator to a control plane and starts each image as a Program
([`hack/android-images-e2e.sh`](../hack/android-images-e2e.sh)). The 9front
row comes from the stand of the Plan 9 port, where the agent with the image
driver ran the `plan9/amd64` variant of unc-hello as a process and it answered
over HTTP ([portability.md](portability.md)).

The reasons behind the cells that do not work:

1. There is no CPython for Plan 9 in the image. py-hello has a `wasip1/wasm`
   variant (CPython built for WASI), which a 9front agent with the wasm
   runtime could run; it was not checked there.
2. blink on NetBSD is built without epoll: epoll-shim, which supplies epoll on
   top of kqueue on the other BSDs, does not configure on NetBSD 10, and Redis
   and nginx stop at "Failed creating the event loop".
3. Plan 9 has no Linux emulator and no Linux binary compatibility; images
   without a Plan 9 build can only run there as a wasm variant.
4. blink on Apple silicon emulates x86-64 with 16 KiB host pages. glibc
   programs that rely on 4 KiB page alignment fail: jemalloc in Redis reports
   broken `MADV_DONTNEED` and aborts, nginx exits before it listens.
5. blink for Windows is a Cosmopolitan program, and its linear memory does not
   fit the Windows address space it gets: "unrecoverable mmap() crisis", also
   with `-m`.
6. These images start with `docker-entrypoint.sh`, a shell script that then
   starts the real program by its path in a Linux root. Android's shell runs
   the script, but the program it starts goes to the kernel directly, which
   does not find the glibc loader; without `chroot` there is no way to give
   it one. Images whose entrypoint is the program itself (python, busybox,
   py-hello) run through the loader of the image.
7. Under blink nginx runs in its single-process mode
   (`-g 'daemon off; master_process off;'`, set by the Program's variant):
   its worker processes do not get events from the listening sockets they
   inherit through epoll-shim. To get this far blink was extended with
   `eventfd`, `FIOASYNC` and epoll-shim's `close`
   ([`images/scripts/blink-eventfd.patch`](../images/scripts/blink-eventfd.patch)).
8. Node's V8 crashes under blink: with the `eventfd` patch libuv starts its
   loop, and then the code V8 generates faults with SIGSEGV. On illumos and
   NetBSD libuv stops earlier: its `uv_loop_init` fails.
9. Android's seccomp filter for apps kills the glibc programs the app starts
   with SIGSYS ("bad system call"). The filter allows the system calls that
   bionic, Android's C library, makes, and on x86_64 it refuses `access`,
   `set_robust_list`, `rseq` and `clone3`, which glibc's loader and its
   threads make at startup. `adb shell` has no such filter, which is why the
   same images run there through the loader. Static Go programs avoid these
   calls, so unc-hello and Caddy run in both columns. The refused calls were
   listed on the emulator with `uncontained-agent syscalls`, which tries
   every x86_64 system call in a child process; an arm64 phone, whose system
   call table has no `access`, was not checked.

## Moving a container with its state

A container keeps its state in a volume: the directory `$UNC_STATE`, which the
agent packs into the Run's checkpoint (at most 64 KiB compressed) and unpacks
on the next machine. In the cast [r6-03-container-move](casts/r6-03-container-move.gif) a counter in
unc-hello increments a number in its volume every two seconds and moves from
Linux to FreeBSD, then to a Windows runner and then to illumos. Each machine
runs its own native variant, and the counter continues where the previous one
stopped:

| hop | periodic checkpoint before the move | first count written on the new machine |
|---|---|---|
| Linux (chroot) to FreeBSD | 15 | 20 |
| FreeBSD to Windows | 39 | 43 (the restored file held 42) |
| Windows to illumos | 59 | 66 |

The checkpoint shown before each move is the periodic one, taken every five
seconds. The counter keeps running until the old machine stops it, and the
agent takes a final checkpoint after the stop, so the new machine continues
from the last number the old one wrote rather than from the periodic
checkpoint. The history of the Run records the four placements: placed on
Linux, then moved from Linux, from FreeBSD and from Windows.

## Casts

- [r6-03-container-move](casts/r6-03-container-move.gif): a stateful container moves
  Linux, FreeBSD, Windows, illumos.
- [r6-02-portability-matrix](casts/r6-02-portability-matrix.gif): one image, unc-hello,
  on six systems at once: Linux in a chroot, FreeBSD, OpenBSD, illumos, macOS
  and Windows.
