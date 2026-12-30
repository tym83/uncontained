# uncontained

The Kubernetes API without containers, on every operating system.
[Install it](INSTALL.md) on your computer, on any Kubernetes or in Cozystack.

Kubernetes 1.37 ships, as an alpha sample, a *generic control plane*
([KEP-4080](https://github.com/kubernetes/enhancements/issues/4080),
`k8s.io/kubernetes/pkg/controlplane/apiserver/samples/generic`): the API
server with RBAC, CRDs, namespaces, secrets, config maps, leases and events,
but without Pods, Nodes or Services. uncontained builds on it:

- `uncontained-apiserver` is that sample with an optional embedded etcd and
  self-made certificates and tokens, so one binary is the whole control
  plane. It runs in-process the two controllers the generic plane keeps from
  kube-controller-manager (the garbage collector and the namespace
  controller) and the uncontained controller.
- `uncontained-agent` turns a machine into a member: Linux, FreeBSD,
  OpenBSD, NetBSD, illumos, Windows, macOS, Android, Plan 9 and a browser tab.
  It does not use client-go (which does not build for Plan 9), only
  `net/http` and `encoding/json`, and only makes outbound HTTPS requests, so
  a machine behind NAT or on mobile data can join.
- `kubectl-uncontained` is a kubectl plugin: per-machine join links and QR
  codes, moving a Run to another machine, printing a Run's output.

## API

Group `uncontained.dev/v1alpha1`:

| Kind | Scope | What it is |
|---|---|---|
| `Machine` | cluster | a computer running the agent; status: OS, architecture, version, capabilities, heartbeat, round trip to the API, `Ready` |
| `Program` | namespace | what to run: per-OS commands (`variants`), a WebAssembly module (`wasm`), an installed application (`app`) or a multi-platform OCI image (`image`), with the builds it has listed in `platforms`; one Run per matching machine, or `replicas` Runs that move when a machine goes away |
| `Run` | namespace | one Program instance on one Machine: phase, PID, exit code, last lines of output, checkpoint, placement history |

Runs are owned by their Program, so deleting a Program lets the garbage
collector delete its Runs, and the agents stop the processes.

Each machine reports what it can run as capabilities: `exec`, `wasm`,
`app:google-chrome@<major>`, `container:<os>/<arch>;isolation=<kind>`. When
a Program lists several builds, the controller gives every machine the best
one it can run: a native build first, then a sandboxed or virtualised one,
then the WebAssembly build. The full contract is in
[docs/interfaces.md](docs/interfaces.md).

## Quick start

[INSTALL.md](INSTALL.md) has the whole way, from downloading the programs to the
first machine: on your own computer, on any Kubernetes and in Cozystack. To try
uncontained without installing anything, open
[the lab](https://tym83.github.io/uncontained/lab/), where the control plane and
the machines are in a page of your browser.

```sh
# The control plane: certificates, tokens and etcd are created on first start.
uncontained-apiserver --data-dir ./data --embedded-etcd-dir ./etcd --tls-san cp.example.com
export KUBECONFIG=./data/admin.kubeconfig
kubectl api-resources            # no pods, nodes or services

# A machine: a per-machine token in a join link (add --qr for a QR code).
kubectl uncontained join laptop --server https://cp.example.com:6443 > laptop.join
uncontained-agent -join-file laptop.join   # the link stays out of the process list

kubectl get machines -o wide
kubectl apply -f examples/hello.yaml
kubectl get runs -o wide
kubectl uncontained output hello-laptop
```

## Moving work between machines

A Program with `replicas` is placed on ready machines that match its
selector; when a machine stops sending heartbeats for longer than its lease
(40 seconds by default, plus `--machine-grace`), the controller moves its
Runs to another machine. `kubectl uncontained move <run> --to <machine>`
moves one by hand.

State moves with the Run only at the application level, through a state
adapter. With `wasm-file`, a WebAssembly module keeps its state in
`/state/checkpoint`; the agent saves that file into the Run's status every
`state.intervalSeconds` and when the Run is moved, and the next machine
restores it before starting the module. With `chrome-cdp`, the agent reads
the open tabs of Google Chrome over the DevTools protocol and opens them
again on the next machine. This is application-level checkpointing, not
live migration of a process.

## Install in Cozystack

uncontained is a catalog of four applications for
[Cozystack](https://cozystack.io), a platform for building clouds. An administrator
connects it once:

```sh
cozypkg tap oci://ghcr.io/tym83/uncontained/catalog:v0.3.0
cozypkg add uncontained.apps
```

Then a tenant orders the control plane from the dashboard, or with a manifest:

```yaml
apiVersion: apps.cozystack.io/v1alpha1
kind: Uncontained
metadata:
  name: demo
  namespace: tenant-example
spec:
  host: uncontained.example.org
  linuxMachines: 2
```

It runs as an unprivileged pod in the namespace of the tenant. Any computer that
reaches the host can join it, and so can the browser tab that shows the
console:

![The console: two Linux machines in the cluster and this browser tab, which runs a WebAssembly Program](docs/img/console.png)

[INSTALL.md](INSTALL.md#in-cozystack) has every step, and
[marketplace/README.md](marketplace/README.md) describes the applications, their
values and the certificates that the machines see.

## Demo

Recorded on a stand with VMs in a Cozystack cluster (Debian, FreeBSD,
OpenBSD, NetBSD, OmniOS, 9front), a MacBook behind NAT and GitHub-hosted
Windows and macOS runners; each cast has a `.cast`, a `.gif` and the plain
text next to it in [docs/casts](docs/casts).

All casts with one line each: [docs/casts](docs/casts/README.md).

#### Everything at once

| Cast | What it proves |
|---|---|
| [00-everything](docs/casts/00-everything.gif) | one stand, one recording: the core alone, the container module and the node provider installed, machines on ten systems, one Deployment over seven of them, exec into a jail and a zone, a container and Chrome moving, the module removed while Programs keep running |

#### Rung 1: a generic core

| Cast | What it proves |
|---|---|
| [r1-01-api-resources](docs/casts/r1-01-api-resources.gif) | the generic control plane serves Machines, Programs and Runs, and no Pods, Nodes or Services |
| [r1-02-gc](docs/casts/r1-02-gc.gif) | the stock garbage collector of the core deletes a Program's Runs, and the agents stop the processes |

#### Rung 3: any OS is a machine

| Cast | What it proves |
|---|---|
| [r3-01-machines](docs/casts/r3-01-machines.gif) | one agent joins nine machines on eight operating systems to the same control plane |
| [r3-02-hello](docs/casts/r3-02-hello.gif) | one kubectl apply runs the same job on every operating system |
| [r3-03-platforms](docs/casts/r3-03-platforms.gif) | each machine gets the best build it can run: native where it exists, WebAssembly elsewhere |
| [r3-04-cross-compile](docs/casts/r3-04-cross-compile.gif) | the agent cross-compiles for twelve targets, and the log shows where the stock apiserver build stops |

#### Rung 4: workloads move

| Cast | What it proves |
|---|---|
| [r4-01-wasm-move](docs/casts/r4-01-wasm-move.gif) | a WebAssembly job moves Plan 9 -> Windows -> macOS -> illumos and keeps counting from its checkpoint |
| [r4-02-reschedule](docs/casts/r4-02-reschedule.gif) | when a laptop goes away, the controller moves its Run to FreeBSD, which resumes from the last checkpoint |

#### Rung 5: an application is the unit

| Cast | What it proves |
|---|---|
| [r5-01-chrome](docs/casts/r5-01-chrome.gif) | Google Chrome is a Program whose state is its open tabs, and the tabs move from macOS to Windows |
| [r5-02-chrome-android](docs/casts/r5-02-chrome-android.gif) | the tabs move from Linux to Chrome on Android and back; on the phone they are read through Wireless debugging |

#### Rung 6: containers are a per-OS capability

| Cast | What it proves |
|---|---|
| [r6-01-image](docs/casts/r6-01-image.gif) | one OCI image index with native variants: each machine pulls and runs the one for its own OS |
| [r6-02-portability-matrix](docs/casts/r6-02-portability-matrix.gif) | the same image runs on every operating system of the stand, natively or as WebAssembly |
| [r6-03-container-move](docs/casts/r6-03-container-move.gif) | a container keeps the data in its volume while it moves Linux -> FreeBSD -> Windows -> illumos |
| [r6-04-pods-on-every-os](docs/casts/r6-04-pods-on-every-os.gif) | the same image runs as a Pod on seven systems: containerd on Linux, a jail on FreeBSD, processes elsewhere, behind one Service |
| [r6-05-illumos-zones](docs/casts/r6-05-illumos-zones.gif) | Pods on illumos run in non-global zones with their own addresses and capped CPU and memory |

#### Rung 7: a core and a removable module

| Cast | What it proves |
|---|---|
| [r7-01-core-alone](docs/casts/r7-01-core-alone.gif) | the core alone: no pods, nodes or services, and few processes |
| [r7-02-install-module](docs/casts/r7-02-install-module.gif) | one kubectl apply installs the stock container module behind the core |
| [r7-03-workloads](docs/casts/r7-03-workloads.gif) | unmodified kubelet, scheduler, controller manager and kubectl work through the core |
| [r7-04-remove-module](docs/casts/r7-04-remove-module.gif) | removing the module takes Pods and Services away while the core and its Programs keep running |
| [r7-05-two-modules](docs/casts/r7-05-two-modules.gif) | two implementations of the Pod API side by side: the stock kubelet and unc-node-provider |

#### Ports

| Cast | What it proves |
|---|---|
| [p-01-apiserver-everywhere](docs/casts/p-01-apiserver-everywhere.gif) | the control plane with embedded etcd runs on FreeBSD, OpenBSD, NetBSD and illumos |
| [p-02-plan9-control-plane](docs/casts/p-02-plan9-control-plane.gif) | the control plane runs on 9front, and agents of Linux and Plan 9 join it |

More: [Android](docs/android.md), [GitHub runners without secrets](docs/github-oidc.md),
[agent overhead](docs/overhead.md), [cross-compiling](docs/cross-compile.md),
[the stand](docs/stand.md).

## Building

```sh
go build ./cmd/uncontained-agent          # any GOOS, CGO_ENABLED=0
go build ./cmd/uncontained-apiserver      # vendors Kubernetes; see CI for the OS matrix
```

The CI builds the agent for every supported target and records which
targets the apiserver builds for. Tags `v*` publish the binaries, the
Android APK and the image `ghcr.io/tym83/uncontained-apiserver`.

## License

Apache License 2.0, see [LICENSE](LICENSE).
