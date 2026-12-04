# Interfaces

This page is the contract between the parts of uncontained: the API
(CRDs), the agent's protocol, the driver and state-adapter extension points
and the hook for handlers in the apiserver's request chain. Change it in the
same pull request as the code.

## API: `uncontained.dev/v1alpha1`

The schemas live in [`deploy/crds/`](../deploy/crds) and are installed by
the apiserver on start; the Go types are in
[`pkg/api/v1alpha1`](../pkg/api/v1alpha1/types.go) (plain structs, no
apimachinery, so that the agent builds for Plan 9).

### Machine (cluster-scoped)

- `metadata.labels`: the agent sets `uncontained.dev/os` (GOOS),
  `uncontained.dev/arch` (GOARCH), `uncontained.dev/hostname`, plus any
  `-labels` it was given.
- `spec.unschedulable`: keeps new Runs off.
- `status` (written by the agent at every heartbeat): `os`, `arch`,
  `hostname`, `osVersion`, `agentVersion`, `capabilities[]`,
  `lastHeartbeat`, `rttMilliseconds` (round trip of the heartbeat),
  `conditions[type=Ready]`. The controller sets `Ready=False`,
  reason `HeartbeatTimeout`, when the machine's Lease is older than its
  `leaseDurationSeconds` plus `--machine-grace`.

### Capabilities

Strings in `Machine.status.capabilities`; the controller places Runs by
them.

| Capability | Meaning |
|---|---|
| `exec` | runs OS processes (`variants`) |
| `wasm` | runs WASI preview 1 modules (wazero, every GOOS) |
| `app:<name>@<major>` | an installed application, e.g. `app:google-chrome@143` |
| `container:<os>/<arch>;isolation=<kind>` | runs OCI images of that platform; `isolation` is `process`, `chroot`, `jail`, `zone`, `namespaces`, `sandbox` or `vm` |

### Program (namespaced)

| Field | |
|---|---|
| `selector` | label selector over Machines |
| `replicas` | unset: one Run per eligible machine (DaemonSet-like); set: that many Runs, moved off machines that go NotReady |
| `preferred[]` | `{weight, selector}`: preferred machines in replicas mode |
| `variants[]` | `{os, arch, command, args, env}`; exact os+arch, then os, then the variant without os |
| `wasm` | `{url + sha256 | configMap{name,key}, args, env}` |
| `app` | `{name, minMajor, args}` |
| `image` | OCI reference (multi-platform index) |
| `platforms[]` | the builds the program has, `os/arch` or `wasip1/wasm`; see Platform placement below |
| `state` | `{adapter: wasm-file | chrome-cdp | profile-dir, intervalSeconds, objectStore{endpoint,bucket,secretName}}` |
| `restartPolicy` | `Always`, `OnFailure`, `Never` (default) |

Without `platforms`, exactly one of `variants`, `wasm`, `app`, `image` is
meant to be set. With `platforms`, a program may carry several builds at
once (for example native `variants` for linux and freebsd plus a `wasm`
module for everything else), and each Run gets exactly one of them.

#### Platform placement

For every machine the controller ranks the builds it can run:

1. native: `os/arch` equals the machine's and it has `exec` (variants), or a
   `container:<os>/<arch>;isolation=process` driver for that platform (image);
2. sandbox: a container driver with `isolation` `jail`, `zone`, `namespaces`
   or `sandbox` (a Linux image in a FreeBSD jail, an illumos lx zone);
3. vm: a container driver with `isolation=vm` (a Linux image on a Mac);
4. wasm: `wasip1/wasm` on a machine with the `wasm` capability.

A machine with no build is not eligible. In replicas mode the controller
spreads Runs first, then picks the best rank, then the preferred machines.
The choice is written to `Run.spec.platform`, e.g. `freebsd/amd64;native`,
`linux/amd64;isolation=jail`, `wasip1/wasm;wasm`, and shown by
`kubectl get runs -o wide`.


#### Image driver (agent)

Every agent that can start processes (all but Plan 9 and the browser)
reports `container:<its os>/<its arch>;isolation=process`. For a Run with
`image`, it pulls the variant for its own platform with go-containerregistry
(anonymous; registries on private addresses over plain HTTP), unpacks the
layers once per digest under `<state-dir>/images/`, and starts the
entrypoint as a process in that directory, following the rules for
multi-OS images. Drivers with real isolation (jails, zones, namespaces, a
VM) register their own `container:` capabilities with `RegisterDriver`.

### Run (namespaced, created by the controller)

- Owner: its Program (`controller: true`, `blockOwnerDeletion: true`); the
  garbage collector deletes Runs of a deleted Program.
- Labels: `uncontained.dev/machine` (the agent watches by it),
  `uncontained.dev/program`, `uncontained.dev/os`, and
  `uncontained.dev/index` in replicas mode.
- `spec`: `program`, `machineName`, `os`, and the resolved `command`,
  `args`, `env` or `wasm`, `app`, `image`, `state`, `restartPolicy`.
  Moving a Run = changing `spec.machineName`
  (`kubectl uncontained move`); the controller then re-resolves the spec
  for the new machine's OS and moves the label in the same patch.
- `status` (written by the agent; the controller writes only `phase:
  Pending` at creation and `message` on placement): `phase` (`Pending`,
  `Running`, `Succeeded`, `Failed`, `Released`), `machine`, `os`, `pid`,
  `exitCode`, `startedAt`, `finishedAt`, `restarts`, `message`,
  `output[]` (last 20 lines), `checkpoint{adapter, data (base64, at most
  64 KiB), sequence, machine, os, time}`, `history[]{machine, os, since,
  reason}`.

## Agent protocol

The agent uses only HTTPS requests it starts itself, with a bearer token:

1. `GET/POST /apis/uncontained.dev/v1alpha1/machines/<name>`, then a merge
   patch of its labels.
2. Every `-heartbeat` (10 s): merge patch of
   `/apis/coordination.k8s.io/v1/namespaces/uncontained-system/leases/<name>`
   (`renewTime`, `leaseDurationSeconds`, default 40 s), then a merge patch
   of the Machine's `/status`.
3. `GET /apis/uncontained.dev/v1alpha1/runs?labelSelector=uncontained.dev/machine=<name>`
   across namespaces, then a watch from the list's `resourceVersion` with
   `allowWatchBookmarks=true` and `timeoutSeconds=300`, resumed from the
   last seen `resourceVersion` after a broken link, relisted after `410
   Gone`, with exponential backoff from 1 s to 30 s.
4. Status writes are GET + PUT `/status` with the object's
   `resourceVersion`, retried on conflict, and skipped when
   `status.machine`/`spec.machineName` no longer name this machine.
5. Handoff when a Run moves: the old machine sees the Run leave its watch,
   stops it, writes the final checkpoint and `phase: Released`; the new
   machine waits up to 20 s for that (not at all if the old machine is
   NotReady), then restores the checkpoint and starts.

A join link carries everything a machine needs:
`uncontained://join?server=<url>&token=<token>&name=<machine>[&ca=<base64url PEM>]`
(`pkg/join`). `kubectl uncontained join <machine>` creates the machine's
ServiceAccount in `uncontained-system`, its Machine and Lease, RBAC that
lets it change only those two, and a TokenRequest token.

## Agent extension points

- **Drivers** (`pkg/agent/driver.go`): `Driver{Name, Capabilities(*Agent),
  Accepts(RunSpec), Start(ctx, *supervisor, RunSpec, restore []byte)
  (process, error)}`; `RegisterDriver` puts one ahead of the built-in
  `wasm` and `exec`. A `process` has `PID`, `Wait`, `Stop` and
  `Checkpoint`.
- **State adapters**: a driver's `process.Checkpoint()` returns the
  adapter's state; the supervisor stores it in `status.checkpoint` and
  hands it to `Start` as `restore` on the next machine. Adapters whose
  state is larger than 64 KiB put it in object storage and store a
  reference.

## Apiserver request chain hook

[`pkg/chain`](../pkg/chain/chain.go): `chain.Register(func(next
http.Handler) http.Handler)` from an `init` in a package imported by
`cmd/uncontained-apiserver`. When any wrapper is registered, the apiserver
builds the aggregator's chain as
`DefaultBuildHandlerChain(chain.Wrap(apiHandler), config)`: wrappers see
each request after authentication, authorization, audit and priority and
fairness, with the user in the request context
(`k8s.io/apiserver/pkg/endpoints/request.UserFrom`), and before the API mux
and the aggregator's proxying. A wrapper may serve the request (for
example proxy `/api/v1/pods...` to a container module, and merge the
module's resources into the `/api/v1` discovery document) or call `next`.

Packages that need a client or the front-proxy certificate register a start
hook with `chain.OnStart(func(ctx, chain.Start) error)`; the apiserver
calls the hooks from a post-start hook with `Start{Loopback,
ProxyClientCert, ProxyClientKey}` (the last two are
`--proxy-client-cert-file` and `--proxy-client-key-file`). Hooks must not
block. `pkg/delegation` uses both: it is imported by
`cmd/uncontained-apiserver` and does nothing until a `ResourceDelegation`
object exists (docs/resource-delegation.md).

## Multi-OS images

An image for uncontained is an ordinary OCI index whose entries are native
builds for each OS (`tools/cmd/unc image assemble` builds them from
`images/`). Whoever runs a variant natively (the agent, `unc image run`)
follows these rules:

- Absolute paths in `Entrypoint`, `Cmd` and `WorkingDir` are relative to
  the unpacked rootfs; on Windows `C:\` means the rootfs.
- `${UNC_ROOTFS}` in `Env` and arguments is replaced by the rootfs path on
  the host; inside a chroot, jail or zone it is empty.
- Arguments given at run time (`spec.args` of a Program variant, or
  `unc image run REF -- ARGS`) are appended to `Entrypoint` and `Cmd`.
- `$UNC_STATE` is the Run's volume when the Program has
  `state: {adapter: volume}`: a directory packed into the Run's checkpoint
  and restored on the next machine (at most 64 KiB compressed).
- `WorkingDir` is `/` (the rootfs), so relative paths in arguments work the
  same natively and in a container.
- The first N layers, where N is the config label
  `dev.uncontained.base-layers`, come from the Windows base image
  (nanoserver); a native runner may skip them.
- `wasip1/wasm` variants expect the rootfs pre-opened as `/`; a server
  variant listens on a pre-opened socket passed as `UNC_LISTEN_FD`.
- The agent sets `UNC_MACHINE`, `UNC_ISOLATION` and `UNC_RUN` for the
  process.
