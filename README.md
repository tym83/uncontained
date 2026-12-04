# uncontained

The Kubernetes API without containers, on every operating system.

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

## Demo

Recorded on a stand with VMs in a Cozystack cluster (Debian, FreeBSD,
OpenBSD, NetBSD, OmniOS, 9front), a MacBook behind NAT and GitHub-hosted
Windows and macOS runners; each cast has a `.cast`, a `.gif` and the plain
text next to it in [docs/casts](docs/casts).

| Cast | What it shows |
|---|---|
| [01-api-resources](docs/casts/01-api-resources.gif) | the generic control plane: no Pods or Nodes, three new kinds |
| [02-machines](docs/casts/02-machines.gif) | nine machines on eight operating systems in one table |
| [03-hello](docs/casts/03-hello.gif) | one Program, every OS answers |
| [04-gc](docs/casts/04-gc.gif) | deleting a Program: the garbage collector removes the Runs, the agents stop the processes |
| [05-wasm-move](docs/casts/05-wasm-move.gif) | a wasm job moves Plan 9 → Windows → macOS → illumos and keeps counting |
| [06-reschedule](docs/casts/06-reschedule.gif) | the MacBook goes away; its Run moves to FreeBSD and resumes |
| [07-platforms](docs/casts/07-platforms.gif) | native builds where they exist, the wasm build elsewhere |
| [08-cross](docs/casts/08-cross.gif) | the agent builds for 12 targets; where the apiserver build stops |
| [09-chrome](docs/casts/09-chrome.gif) | Chrome with its tabs moves from macOS to Windows |
| [10-image](docs/casts/10-image.gif) | one OCI image, five native variants, each machine runs its own |
| [10b-chrome-android](docs/casts/10b-chrome-android.gif) | Chrome's tabs move from Linux to Chrome on Android and back, read through Wireless debugging |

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
