# Overhead

## The agent

Measured on the demo stand on 2026-12-03 with agent v0.1.3-dev: each machine
ran a Program that printed the resident memory and CPU time of its parent
process, which is the agent. The agent was idle apart from its heartbeat
(every 10 seconds), a watch on its Runs and a list every 20 seconds (every
5 seconds on the MacBook, which sits behind a tunnel that buffers watches).

| Machine | OS | Resident memory | CPU time | Running for |
|---|---|---|---|---|
| unc-openbsd | OpenBSD 8.0 | 9.0 MiB | 0.06 s | 3 min 43 s |
| unc-freebsd | FreeBSD 15.0 | 12.4 MiB | 0.07 s | 3 min 43 s |
| unc-linux | Debian 13, Linux 6.12 | 13.9 MiB | < 1 s | 3 min 29 s |
| macbook | macOS 26.4 (arm64) | 19.1 MiB | 0.63 s | 3 min 17 s |
| unc-omnios | OmniOS r151060 (illumos) | 19.3 MiB | 71 s | 3 min 43 s |
| unc-9front | 9front (Plan 9) | 42.8 MiB (image size) | < 1 s | about 55 min |
| gh-windows | Windows Server 2025 (GitHub runner) | 48.9 MiB (working set) | 7.4 s | 20 min |
| unc-netbsd | NetBSD 10.1 | 57.8 MiB | 0.99 s | 3 min 43 s |
| gh-macos | macOS 26.7 (GitHub runner) | 69.9 MiB | 1.72 s | 20 min |

The two GitHub runners and the NetBSD VM had run wasm jobs before the
measurement, and the wazero runtime keeps compiled modules in memory; the
other agents had only run processes. The illumos agent uses noticeably more
CPU while idle than the others; the cause is not yet known.

## Sizes

| Artifact | Size |
|---|---|
| agent, linux/amd64 (stripped) | 8.7 MiB |
| agent, plan9/amd64 | 8.4 MiB |
| agent, darwin/arm64 | 8.3 MiB |
| control plane (apiserver, etcd, controllers) | 159 MiB |
| primes, native linux/amd64 | 3.0 MiB |
| primes, wasip1 (TinyGo, -opt=z) | 551 KiB |

The agent is one static binary with no dependency on client-go; its size
comes mostly from the Go runtime, TLS and the wazero runtime.

## Native, blink and wasm for the same workload

An image reaches a machine as its native variant, as its Linux variant under
blink or as its wasm variant, and the three differ in speed, start-up time and
memory. The measurement below runs one program in all three forms: unc-hello,
whose `-bench N` mode counts the primes below N by trial division, a loop of
integer arithmetic and branches. [`hack/stand/img-overhead.sh`](../hack/stand/img-overhead.sh)
takes three numbers for each form:

- start-up: the time from exec to exit of `unc-hello -once`, the mean of ten
  runs; for wasm, the run time `unc` reports for compiling and running the
  module, the median of five runs;
- CPU loop: `-bench 3000000` as timed by the program itself (216 816 primes);
- memory: the peak resident set during the loop. For wasm it is the `unc`
  process, which holds wazero, its compiler and the module.

The stand machines are VMs with two virtual CPUs on the same hosts
(2026-12-04, image tag `sha-3db66ba`); macOS and NetBSD are GitHub runners.

| OS | form | start-up | CPU loop | peak memory |
|---|---|---|---|---|
| Linux (Debian 13) | native | 3 ms | 0.60 s | 8.8 MiB |
| Linux (Debian 13) | wasm | 3.5 s | 1.13 s | 163 MiB |
| FreeBSD 15.0 | native | 1 ms | 0.61 s | 7.2 MiB |
| FreeBSD 15.0 | blink | 53 ms | 21.0 s | 16.9 MiB |
| FreeBSD 15.0 | wasm | 3.1 s | 1.26 s | 160 MiB |
| OpenBSD 8.0 | native | 4 ms | 0.60 s | 4.2 MiB |
| OpenBSD 8.0 | blink (no JIT) | 180 ms | 398 s | 10.1 MiB |
| OpenBSD 8.0 | wasm (interpreter) | 0.51 s | 71.0 s | 270 MiB |
| illumos (OmniOS) | native | 7 ms | 0.66 s | 4.0 MiB |
| illumos (OmniOS) | blink | 56 ms | 16.7 s | 11.8 MiB |
| illumos (OmniOS) | wasm | 3.7 s | 1.16 s | 157 MiB |
| NetBSD 10.1 (runner VM) | native | 2 ms | 0.85 s | 4.4 MiB |
| NetBSD 10.1 (runner VM) | wasm | 3.1 s | 0.88 s | 158 MiB |
| macOS 26 (arm64 runner) | native | 4 ms | 0.23 s | 9.8 MiB |
| macOS 26 (arm64 runner) | wasm | 2.3 s | 0.92 s | 171 MiB |

A native variant costs nothing: it is the program itself. blink with its JIT
runs this loop 25 to 35 times slower than native code and starts in about
50 ms, with two to three times the memory. OpenBSD allows no writable and executable
mappings outside `wxallowed` file systems, so blink runs there without its
JIT, and the loop is about 660 times slower. wasm compiled by wazero runs the
loop at half the native speed, but compiling the 3.5 MB module takes three
seconds on every start, and the compiler needs about 160 MiB. wazero has no
compiler for OpenBSD and falls back to its interpreter there, which starts
faster and runs the loop 120 times slower.

Two forms are missing from the table. blink cannot run this program on NetBSD
and on macOS: Go's runtime needs epoll, which blink takes from the host, and
neither system has it (on FreeBSD and OpenBSD blink gets it from epoll-shim).
On Windows `/usr/bin/time` is not available to the script, and the CI job
`overhead-run` measures Python there instead: the native interpreter runs the
same loop as on macOS, while blink fails with "unrecoverable mmap() crisis".
