# Agent overhead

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
