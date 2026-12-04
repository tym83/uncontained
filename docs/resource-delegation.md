# Resource-level delegation: the core and a removable container module

uncontained's API server is the generic control plane of KEP-4080: the
Kubernetes API without Pods, Nodes or Services. This page shows how the
container part of Kubernetes can be put back as a separate, removable
module, so that an **unmodified** kubelet, kube-scheduler,
kube-controller-manager, kube-proxy and kubectl of v1.37.3 work against the
core, and the module can be removed again while the core keeps running.

All references are to Kubernetes v1.37.3 (`k8s.io/kubernetes` at tag
`v1.37.3`; kube-aggregator is `staging/src/k8s.io/kube-aggregator`, shortened
to `kube-aggregator/` below).

## Why aggregation alone is not enough

The aggregator hands a whole group-version to another server with an
APIService object. That works for the workload groups (`apps`, `batch`,
`autoscaling`, `policy`, `networking.k8s.io`, `discovery.k8s.io`,
`node.k8s.io`, `scheduling.k8s.io`, `storage.k8s.io`, `resource.k8s.io`),
which the generic control plane does not serve at all. It does not work for
the legacy core group, because `core/v1` mixes kinds the core keeps
(namespaces, secrets, configmaps, service accounts, events, resource quotas)
with kinds that belong to containers (pods, nodes, services, endpoints,
persistent volumes and claims, replication controllers, pod templates,
limit ranges, component statuses).

What the source says:

- The legacy group is a single APIService named `v1.`
  (`kube-aggregator/pkg/apiserver/apiserver.go:83`). For it the proxy path
  is all of `/api`, not a group-version:
  `kube-aggregator/pkg/apiserver/apiserver.go:552-553` (add) and `:624-625`
  (remove); after registering it, `AddAPIService` returns early (`:581`).
- Whether a request is served locally or proxied is decided per APIService,
  by `spec.service == nil` (`kube-aggregator/pkg/apiserver/handler_proxy.go:216-217`).
  So `v1.` *can* technically point at a remote service, but then every
  `/api/...` request goes there, namespaces and secrets included. There is
  no field for a subset of resources; validation allows only version `v1`
  for the empty group and nothing else
  (`kube-aggregator/pkg/apis/apiregistration/validation/validation.go:55`).
- The control plane registers `v1.` itself with "sync on start"
  (`pkg/controlplane/apiserver/aggregator.go:359-361`), so any change to it is
  overwritten on the next restart
  (`kube-aggregator/pkg/controllers/autoregister/autoregister_controller.go:242`).
- `/apis` discovery skips the legacy group altogether
  (`kube-aggregator/pkg/apiserver/handler_apis.go:84`); `/api` and `/api/v1`
  discovery come from the local server only.

Answer to the first question: **an APIService cannot route individual legacy
core resources to a remote server; `v1.` is all or nothing, and it is
always Local in practice.**

Two more findings about the generic control plane matter for any module:

- The sample disables the aggregator's remote availability controller
  (`pkg/controlplane/apiserver/samples/generic/server/config.go:110`), because
  that controller needs the Service and EndpointSlice informers of the core
  API (`kube-aggregator/pkg/apiserver/apiserver.go:354-357`). Without an
  `Available=True` condition the aggregator answers 503 for a remote
  APIService (`kube-aggregator/pkg/apiserver/handler_proxy.go:123`, the flag is
  read from the condition at `:235`). As shipped, the generic control plane
  can register remote APIServices but never proxies to them.
- Services are resolved by DNS, `https://<name>.<namespace>.svc:<port>`
  (`pkg/controlplane/apiserver/samples/generic/server/config.go:91`, the
  default `webhook.ServiceResolver`), not through EndpointSlices.
- The core issues service account tokens, but its TokenRequest storage gets
  a pod getter that always answers NotFound
  (`pkg/registry/core/rest/storage_core_generic.go:114`), and a token bound
  to a pod looks the pod up (`pkg/registry/core/serviceaccount/storage/token.go:180`).
  Every pod with a projected service account token needs one from the
  kubelet, so this has to be solved as well.

## Design

```
          kubectl, kubelet, kube-scheduler, kube-controller-manager, kube-proxy
                                       |
                                       v
   core: uncontained-apiserver  (authentication, authorization, audit, APF)
     |   delegation wrapper (pkg/delegation, hooked in with pkg/chain)
     |     /api/v1/.../pods|nodes|services|...   -> proxy to the module
     |     /api, /api/v1, /openapi/v3/api/v1      -> merged discovery and OpenAPI
     |     serviceaccounts/<n>/token for a pod    -> pod checked at the module
     |   aggregator: APIService apps/v1, batch/v1, ... -> proxy to the module
     |   local: namespaces, secrets, configmaps, serviceaccounts, events,
     |          resourcequotas, RBAC, CRDs, leases, uncontained.dev, ...
     v
   module: stock kube-apiserver v1.37.3 + its own etcd
           authentication: front-proxy headers from the core, TokenReview webhook -> core
           authorization:  SubjectAccessReview webhook -> core
           namespace and service account mirror (core -> module)
```

### ResourceDelegation

A cluster-scoped object of the core, `uncontained.dev/v1alpha1`
(`pkg/delegation/crd.yaml`), shaped like an APIService but with a list of
resources:

```yaml
apiVersion: uncontained.dev/v1alpha1
kind: ResourceDelegation
metadata: {name: containers}
spec:
  group: ""            # the legacy group; any group-version the core serves works
  version: v1
  resources: [pods, nodes, services, endpoints, persistentvolumes,
              persistentvolumeclaims, replicationcontrollers, podtemplates,
              limitranges, componentstatuses, bindings]
  service: {namespace: kube-system, name: unc-mod-api, port: 6443}
  caBundle: <base64 PEM>
status:
  conditions: [{type: Available, status: "True"}]
```

The same object delegates resources of any other group-version that the
core serves itself. The stand needs this once: the core's
`certificates.k8s.io/v1` has certificate signing requests and cluster trust
bundles but not `podcertificaterequests`, which the kubelet and the
conformance tests use, so a second ResourceDelegation hands just that
resource to the module (`deploy/module/stand.sh regfile` generates one for
every resource the module has in a group-version the core also serves).

Installing the module is `kubectl apply` of these ResourceDelegations and
one APIService per workload group-version; removing it is `kubectl delete`
of the same objects. Nothing in the core is restarted.

### The request path

`pkg/delegation` registers a wrapper with `pkg/chain`; the apiserver builds
its chain as `DefaultBuildHandlerChain(chain.Wrap(apiHandler))`
(`staging/src/k8s.io/apiserver/pkg/server/config.go:1036`), so the wrapper
sees a request after authentication, authorization, impersonation, audit and
priority and fairness, with `RequestInfo` and the user in the context. For a
resource request whose group, version and resource are in a
ResourceDelegation with an available backend, the wrapper proxies the
request exactly as the
aggregator proxies an APIService: the user, groups and extra go in
`X-Remote-*` headers over TLS with the front-proxy client certificate
(`--proxy-client-cert-file`), and upgrades (exec, attach, port-forward) get
the headers on the request itself, since the upgrade path dials directly
(the same as `kube-aggregator/pkg/apiserver/handler_proxy.go:179`). Watches,
log streaming and every subresource of a delegated resource go along. The
core's `LongRunningFunc` already treats `watch`, `proxy`, `attach`, `exec`,
`log` and `portforward` as long-running
(`pkg/controlplane/apiserver/config.go:198`), so they are not cut by the
request timeout.

Everything else, including requests from the core's own controllers
through the loopback client, goes on to the core's handlers. That is how the
core's namespace controller and garbage collector reach pods: through
discovery and the same wrapper.

### Discovery and OpenAPI

- `GET /api` with `Accept: ...;g=apidiscovery.k8s.io;v=v2` (aggregated
  discovery, what kubectl and client-go use): the core's document plus the
  backend's resources of `v1` that are delegated to it.
- `GET /api/v1` (`APIResourceList`): the same merge, including subresources
  (`pods/log`, `pods/exec`, ...).
- `GET /openapi/v3/api/v1`: the core's paths and schemas plus the backend's;
  `/openapi/v3` advertises the hash of the merged document, so clients that
  cache by hash refetch it when the module comes or goes.
- For another group-version the same happens with `/apis` (aggregated),
  `/apis/<group>/<version>` and `/openapi/v3/apis/<group>/<version>`.

The core does not rewrite proxied responses. The module already rewrites
the links and redirects of pod and service proxies for the path the client
used; an early version rewrote them a second time and put the module's
own address into them (conformance: "Proxy version v1 should proxy through
a service and a pod").

The core's entries win wherever both have one. The backend's documents are
cached for ten seconds. An unavailable backend drops out of discovery and
its resources answer 404 from the core again, as before the module.

### Availability

A goroutine started by the wrapper's start hook (`chain.OnStart`) probes
every ResourceDelegation's backend and every APIService with a service
every ten seconds and writes the `Available` condition, the way the remote
availability controller would (a GET of the group-version's discovery
document as `system:kube-aggregator` in `system:masters`,
`kube-aggregator/pkg/controllers/status/remote/remote_available_controller.go:315`).
For APIServices this replaces the controller the generic sample disables;
the aggregator then proxies to them.

### Tokens

For `POST /api/v1/namespaces/<ns>/serviceaccounts/<name>/token` with
`boundObjectRef.kind: Pod` (the kubelet asks for one for every projected
service account volume), the wrapper does what the core's TokenRequest
storage would do if it could see pods (`pkg/delegation/token.go`): it reads
the service account from the core, the pod and its node from the module,
checks that the pod exists, runs as that service account and has the
referenced UID, and signs a pod-bound token with the core's signing key and
the upstream claims code (`k8s.io/kubernetes/pkg/serviceaccount.Claims`),
including the one-year extension of the kubelet's default 3607-second
tokens.

The core's token authenticator validates such a token by looking the pod
(and node) up through its token getter, and the generic sample's getter
answers NotFound for every pod
(`pkg/controlplane/apiserver/samples/generic/server/serviceaccounts.go`), so
the core rejected its own tokens ("service account token has been
invalidated"). `delegation.TokenGetter` wraps that getter: pods and nodes
are read from the module serving them, everything else as before. It is set
as `Authentication.ServiceAccounts.OptionalTokenGetter` in
`cmd/uncontained-apiserver`. A token therefore stops working when its pod is
deleted, as in a full cluster.

A first version issued the token unbound; the kubelet keys its token cache
by the bound pod's UID and panicked on such a token
(`pkg/kubelet/token/token_manager.go:139`), so pods could neither mount
their token nor be deleted. The upstreamable fix is a pod getter for the
generic control plane's `GenericConfig` that a module can supply.

New namespaces and service accounts are copied into the module
synchronously, before the core answers the create (`pkg/delegation/writethrough.go`):
an asynchronous mirror alone lost the race against the first pod (the
module's ServiceAccount admission refused hydrophone's own pod).

### The module

A stock kube-apiserver v1.37.3 with its own etcd:

- `--requestheader-client-ca-file` trusts the core's front-proxy CA:
  requests through the core arrive with the user already authenticated by
  the core.
- `--authentication-token-webhook-config-file` points at the core's
  TokenReview and `--authorization-mode=Webhook` at the core's
  SubjectAccessReview, so RBAC lives in the core only, for the module's
  resources as well (`deploy/module/manifests/core-rbac.yaml` has the
  bindings for nodes, the module and the mirror).
- `--service-account-key-file` and `--service-account-signing-key-file` are
  the core's keys and the issuer is the core's.
- `--advertise-address` is the core's address and port: the `kubernetes`
  Service that the module maintains points pods at the core, not at the
  module.
- `unc-module-mirror` (`deploy/module/mirror`) copies from the core into the
  module what the module's admission reads from its own storage. Admission
  of a delegated request runs in the module only, so everything that
  admission consults has to be there:
  - namespaces and service accounts (NamespaceLifecycle, ServiceAccount,
    PodSecurity); namespace lifecycle stays with the core. When the core
    deletes a namespace, its namespace controller has already deleted the
    delegated objects through the core; the mirror then deletes and
    finalizes the namespace in the module, which has no namespace
    controller of its own;
  - validating and mutating webhook configurations and admission policies
    with their bindings, so that a webhook registered in the core also sees
    pods and deployments;
  - resource quotas with their status in both directions: the quota
    controller computes usage in the core (it lists pods through
    delegation), the module's quota admission charges each new pod to its
    copy, and the mirror writes that charge back to the core at once.
- Copies have UIDs of their own. Where a client names the core's UID of a
  service account, as the kubelet does in a PodCertificateRequest, the core
  translates it to the copy's UID on create (`pkg/delegation/pcr.go`).

kube-controller-manager (without its namespace and garbage collector
controllers, which the core runs), kube-scheduler, kubelet and kube-proxy
are unmodified and use the core's address and the core's CA.

## Stand

`deploy/module/stand.sh` starts every piece as a systemd unit (`unc-core`,
`unc-mod-*`). `.github/workflows/module.yaml` runs it on one GitHub Actions
runner, records the scenes (`deploy/module/demo.sh`), runs the conformance
smoke set with hydrophone and finally removes the module.

The full conformance runs ran on three Debian 13 VMs (4 CPU, 8 GiB each) in
a Cozystack tenant: one control-plane host with the core, the module's
kube-apiserver, etcd, controller manager, scheduler and the mirror, and two
nodes with containerd, kubelet and kube-proxy. The pod subnets of the nodes
are joined by VXLAN (`stand.sh overlay`). The control-plane host runs no
kubelet, yet the core and the module call admission and conversion
webhooks and the e2e sample API server by their Service name; `stand.sh
svcnet` gives it kube-proxy, a route for the Service range through the
overlay and `.svc` names through CoreDNS.

The core's issuer is the in-cluster `https://kubernetes.default.svc.cluster.local`
(OIDC discovery is tested against it), and the core publishes the
front-proxy CA (`--requestheader-*`), which extension API servers need to
trust requests the core forwards to them.

## Results

### Conformance

Kubernetes v1.37.3 conformance (`registry.k8s.io/conformance:v1.37.3`,
hydrophone `--conformance`, 462 tests, six in parallel) on the three-VM
stand, against the core's address with the module installed. Summaries of
each run are in [`docs/conformance/`](conformance/).

| Run | Passed | Failed | What changed before it |
|-----|--------|--------|------------------------|
| 1 | 418 | 44 | first full run |
| 2 | 456 | 6 | admission objects and quotas copied into the module, no second rewrite of proxied links, Service and DNS access for the control-plane host, delegation of `podcertificaterequests`, in-cluster issuer |
| 3 | 461 | 1 | requestheader flags on the core, quota usage written back to the core, service account UID translated in PodCertificateRequests |

The one failure of run 3, `[DRA] CRUD Tests resource.k8s.io/v1
DeviceTaintRule`, is `etcdserver: request timed out` from the module's etcd
on the stand's slow replicated disk (its log has thousands of "apply
request took too long" warnings); the test passes on its own. The failures
of run 1 fell into these groups:

- 17 admission webhook tests, 3 CRD conversion webhook tests and the
  sample API server: the API servers resolve a webhook by its Service name,
  and the control-plane host had neither cluster DNS nor a route to
  Service addresses; the module also did not know the webhook
  configurations, which live in the core.
- 3 quota tests: quotas live in the core, and the module's quota admission
  saw none.
- 3 tests through the pod proxy: the core rewrote the module's links a
  second time and put the module's address into them.
- 5 pod certificate tests: the core's `certificates.k8s.io/v1` has no
  `podcertificaterequests`.
- OIDC discovery: the issuer `https://uncontained.local` is not reachable
  from pods.
- 11 tests with `etcdserver: request timed out` or a burst of
  `Unauthorized` (a pod lookup for token validation that timed out on the
  busy module); they passed in run 2 after the lookup got retries.

Two smaller sets ran on every push in GitHub Actions on a single host: the
smoke set of five tests (pods, service account tokens, Services, DNS,
`kubectl logs`) passes there as well.

### Before and after

The casts in [`docs/casts/`](casts/) are recorded by the CI job; each has a
`.cast` (asciinema), a `.gif` (agg) and a `.txt`.

1. **The core alone** (`r7-01-core-alone`): `kubectl api-resources` lists 34
   resources; in `v1` only configmaps, events, namespaces, resourcequotas,
   secrets and serviceaccounts. `kubectl get apiservices` shows only
   `Local` group-versions. Processes: `uncontained-apiserver` and the
   uncontained agent.
2. **Installing the module** (`r7-02-install-module`): one `kubectl apply`
   creates the ResourceDelegation `containers` and twelve APIServices
   (`apps`, `batch`, `autoscaling` v1 and v2, `policy`,
   `networking.k8s.io`, `discovery.k8s.io`, `node.k8s.io`,
   `scheduling.k8s.io`, `storage.k8s.io`, `resource.k8s.io`,
   `storagemigration.k8s.io`), all `Available` within seconds;
   `kubectl api-resources` now lists 75 resources, `v1` has pods, nodes,
   services and the rest. The module's processes appear next to the core.
3. **Workloads** (`r7-03-workloads`): unmodified kubectl, kubelet, scheduler and
   controller manager against the core; a Deployment rolls out, a Service
   gets its EndpointSlice, a pod reaches it through cluster DNS, and
   `exec`, `logs` and `port-forward` go through the core to the module and
   on to the kubelet.
4. **Removing the module** (`r7-04-remove-module`): `stand.sh remove` deletes the
   registration and stops the module's units. `v1` is back to the six
   resources of the core, `kubectl get pods` answers `the server doesn't
   have a resource type "pods"`, only `Local` APIServices remain, and the
   uncontained Program started before the module was installed keeps
   printing its ticks: the core and its workloads did not restart.

## Two implementations of the Pod API

The module above serves the Pod API with stock components, and its kubelet
runs Linux containers. The same API can be served for machines that have
no kubelet and no Linux at all: FreeBSD, illumos, OpenBSD, NetBSD, macOS
and Windows hosts that run the uncontained agent. One kube-apiserver of the
module then has Nodes of two kinds, and a Pod lands on either according to
its `nodeSelector`, while kubectl, the scheduler, the controllers and
kube-proxy stay exactly as they are.

### Design: a node provider, not a second API server

There were two ways to do it. The first, chosen here, is a node provider in
the style of virtual-kubelet: `cmd/unc-node-provider` (`pkg/nodeprovider`)
is one process next to the module that plays the kubelet for every
non-Linux Machine of the core. The second would be another implementation
of the Pod API itself, an API server that stores Pods as Machines and Runs.
That would replace the scheduler, the Deployment, ReplicaSet and
EndpointSlice controllers and kube-proxy with code of our own; the node
provider keeps all of them upstream and unchanged, and only the part that a
kubelet does on its own node is new. The two implementations of the Pod API
are therefore the kubelet with containerd and the provider with the
uncontained agents, behind one module.

The provider talks only to the core: Pods and Nodes reach the module
through the ResourceDelegation, while Machines, Runs, ConfigMaps, Secrets
and Leases are the core's own. On the stand it uses the admin kubeconfig;
the rights it needs are nodes, nodes/status, pods, pods/status, leases,
runs, machines (read), configmaps and secrets (read) and
serviceaccounts/token.

**Nodes.** For every Ready Machine whose OS is not `linux` and that runs
images (a `container:` capability), or every Machine matching
`--machine-selector`, the provider keeps a Node of the same name, labelled
`kubernetes.io/os`, `kubernetes.io/arch`, `kubernetes.io/hostname`,
`type=uncontained` and `uncontained.dev/isolation`. Its Ready condition
follows the Machine's heartbeat; capacity is fixed by flags (4 CPU, 8 GiB,
110 pods by default, since the agents do not report it); the kubelet
version reads `uncontained/<agent version>` and the runtime
`uncontained://jail`, `zone`, `chroot` or `process`. Every ten seconds the provider
updates the Node's status and its Lease in `kube-node-lease`, so the node
lifecycle controller of the module treats it like any other node. A Node
whose Machine disappears is deleted. No taint is set: a Deployment without
a node selector spreads over all nodes and every node runs the variant of
the image for its own OS.

**Addresses.** The module's kube-apiserver reaches a kubelet at the Node's
`InternalIP` and `daemonEndpoints.kubeletEndpoint.Port`
(`--kubelet-preferred-address-types InternalIP,Hostname`). For the
provider's Nodes these are the provider's own host and port (10260 by
default), since the provider serves the kubelet API for all of them. A
Pod's IP is the machine's own address: agents now report
`status.addresses` of the Machine (unicast addresses, IPv4 first), and the
processes of a Pod share the machine's network stack.

**Pods.** Each container of a Pod bound to such a Node becomes a Run in the
Pod's namespace, named `<pod>-<container>`, labelled
`uncontained.dev/machine` (the agent selects its Runs by it) and
`uncontained.dev/pod-uid`, with an owner reference to the Pod so the core's
garbage collector removes Runs of Pods that are gone. The Run carries the
image, the platform `<os>/<arch>;isolation=<kind>` of the machine, command
and args with Kubernetes semantics (`command` replaces the entrypoint,
`args` replace the image's Cmd: RunSpec `replaceCmd`), `$(VAR)` references
expanded, the restart policy and the environment resolved by the provider:
plain values, `configMapKeyRef`, `secretKeyRef`, `fieldRef`
(`metadata.name`, `namespace`, `uid`, `labels`, `annotations`,
`spec.nodeName`, `spec.serviceAccountName`, `status.podIP`,
`status.hostIP`), `resourceFieldRef` and `envFrom`.

Volumes become RunSpec `files`: configMap, secret, downwardAPI and
projected volumes are rendered into files at `mountPath/key` (with
`items`, modes and `subPath`), the projected service account token is a
token bound to the Pod, and an emptyDir is an empty directory. The agent
writes them into the Run's own copy of the image's filesystem (hard links
to the shared unpacked image, so a file written for one Pod does not
change another). In a jail, a zone or a chroot the program sees them at their
paths; as a plain process it sees them below `$UNC_ROOTFS`, which the
agent sets to that copy. Other volume kinds (hostPath, persistent volumes)
are not supported, and the files are written once at start: a changed
ConfigMap reaches a Pod only when it is recreated, and the token is not
refreshed.

The Pod's status is derived from its Runs: phase (Pending, Running,
Succeeded, Failed), container states with start and finish times and exit
codes, restart counts, the Ready and ContainersReady conditions, the Pod
and host IP and the start time. When a Pod is deleted, the provider
deletes its Runs (the agent stops the processes) and then removes the Pod
with a grace period of zero, as a kubelet does when its containers have
stopped. A Run that could not start (the image has no variant for the
machine, the pull failed) is started again after ten seconds unless the
restart policy is `Never`; processes that exit are restarted by the agent.
Init containers, probes and resource limits are not applied.

**Kubelet API.** The provider serves TLS on its port and requires a client
certificate from the core's CA, which the module's kube-apiserver presents
(`--kubelet-client-certificate`); its own serving certificate is
self-signed, because the stand's kube-apiserver does not verify kubelet
certificates. `GET /containerLogs/{namespace}/{pod}/{container}` answers
`kubectl logs` from the Run's `status.output` (the agent keeps the last
lines of a Run there), with `tailLines`, `limitBytes` and `follow`, which
polls the Run every second. `exec`, `attach` and `port-forward` go to
the machine through the agent's tunnel, described next.

### Exec, attach and port-forward

`kubectl exec`, `attach` and `port-forward` need a channel from the API to
a process on the machine, and the machines are not reachable: the
runners and many real machines sit behind NAT, and an agent must not
open an inbound port. So the agent opens the channel itself, over the
connection it already has: one WebSocket to the core,

```
GET /apis/tunnel.uncontained.dev/v1alpha1/machines/<name>/proxy
```

with the bearer token it already uses. `tunnel.uncontained.dev` is an
APIService that `unc-node-provider` registers for itself
(`--tunnel-service`, `uncontained-system/unc-node-provider` on port 10261
by default, with its serving certificate as the CA bundle); the core's
aggregator authenticates the agent, checks RBAC (the shared
`uncontained:agent` role grants `get` on `machines/proxy`) and hands the
upgraded connection to the provider with the agent's identity in the
front-proxy headers, as it does for any aggregated API. The provider
accepts only connections that present the core's front-proxy client
certificate (`--requestheader-client-ca-file`), and admits a machine's
tunnel only from an identity that may update that Machine's status, which
it asks the core with a SubjectAccessReview: the machine's own
ServiceAccount, or the user bound to the machine at join (the runners'
OIDC identity). The subresource is called `proxy`, like `nodes/proxy`,
because the API server treats proxy subresources as long-running: no
request timeout and no priority-and-fairness seat held for hours.

Inside the WebSocket runs a yamux session in which the provider opens
streams and the agent accepts them; yamux keepalives every 20 seconds keep
the session alive through proxies that close idle WebSockets (a Cloudflare
tunnel does after 100 seconds). Other options were weighed: HTTP/2 streams
from the agent would need an HTTP/2 server on the agent's side of a
connection it dialled, and gRPC or SSH add a protocol and a dependency for
the same multiplexing; a WebSocket passes every proxy on the way (the
aggregator, Cloudflare), and yamux is small and has no dependencies. Each
stream starts with a JSON line (operation, the Run, the command, whether
there is a terminal and stdin), then exec and attach exchange small frames
(stdin, stdout, stderr, end of stdin, terminal size, exit code), while a
forwarded connection carries raw bytes once the agent has connected.

The provider serves the kubelet's `/exec`, `/attach` and `/portForward`
with the handlers the kubelet uses (`k8s.io/cri-streaming`), so SPDY and
WebSocket clients both work, and bridges each request to a stream of the
pod's machine. Only the module's kube-apiserver may call them: a client
certificate from `--client-ca-file` with the common name
`kube-apiserver-kubelet-client` (`--stream-clients`).

On the machine, exec runs inside the Pod's isolation, next to the main
process:

| isolation | how a command enters it |
|---|---|
| `jail` (FreeBSD) | `jexec <jail>`: the image driver names the jail after the Run |
| `zone` (illumos) | `zlogin <zone>` and `zone-exec`, a chroot into the container's filesystem inside the zone (see Zones on illumos) |
| `chroot` (Linux, illumos) | the same chroot as the main process (`SysProcAttr.Chroot`), with its working directory |
| `process` | a process in the Run's directory; a path of the image (`/unc-hello`) is taken from the Run's filesystem, any other name from the host's `PATH` |

Every command gets the environment the main process got. With `-t` it runs
on a pseudo-terminal: a pty on Unix (`github.com/creack/pty`, session
leader with the pty as its controlling terminal) and a pseudo console on
Windows (ConPTY through `golang.org/x/sys/windows`), with `TERM=xterm` and
terminal resizes. Without `-t`, stdout and stderr stay separate. The exit
code comes back as the kubelet reports it, so `kubectl exec` ends with
`command terminated with exit code N`; a broken connection kills the
command. Attach follows the output of the main process from the moment it
attaches; the Runs' processes are started without stdin and without a
terminal, so attach carries output only. Port forwarding dials the port on
the machine's loopback address: the Pods of these Nodes share the
machine's network (a jail inherits its addresses), so the Pod's port is
the machine's.

### Isolation on each system

The image driver of the agent (`pkg/agent/image_*.go`) picks the
isolation by the system and by whether the agent runs as root:

| system | isolation | how |
|---|---|---|
| Linux | `chroot` | chroot into the unpacked image, `/dev` and `/proc` mounted (stock module Pods use containerd instead) |
| FreeBSD | `jail` | `jail(8)`: a non-persistent jail rooted at the image, the host's network (`ip4=inherit`, `ip6=inherit`), the Pod's name as host name, a devfs under ruleset 4 |
| illumos | `zone` | a non-global zone per Pod (sparse brand, exclusive IP, the Pod's limits as caps), see below |
| illumos without zones | `chroot` | chroot into the image with `/dev` and `/devices` over lofs; the host's `/lib` and `/usr/lib` read-only, because programs on illumos, Go ones included, link libc dynamically |
| OpenBSD, NetBSD, macOS, Windows, and any system without root | `process` | a process group in the image's directory |

### Zones on illumos

When the agent runs as root in the global zone and finds `zoneadm`,
`zonecfg`, `zlogin` and the brand, a Pod on illumos gets a non-global zone
of its own; all containers of the Pod share it, as they would share a
sandbox under containerd. Without root, outside the global zone or without
the zone tools, the agent falls back to chroot (`-disable-zones` forces
that).

**Brand.** OmniOS offers `sparse`, `lipkg`, `pkgsrc`, `bhyve` and `lx`. A
`sparse` zone shares the global zone's `/usr`, `/lib` and `/sbin`
read-only, so it weighs a few megabytes and runs the same binaries as the
host, which is what an illumos image variant expects (programs link the
system's libc dynamically). `lipkg` and `pkgsrc` install a full copy of
the system per zone, `bhyve` is a virtual machine, and `lx` runs Linux
binaries, which the illumos variant of an image is not. The brand is the
package `system/zones/brand/sparse`; the cloud image of OmniOS r151060
does not have it installed, the stand installs it with `pkg install`.

**Start time.** Installing a zone from the package repository took 92 s
on the stand, and the first boot of a zone took another 63 s, most of it
spent importing the service manifests. The agent therefore installs one
template zone, `unc-template`, boots it once and halts it, which takes
about two minutes once per machine. Every Pod then gets a ZFS clone of the
template (`zoneadm clone`, 6 s), which boots to its address in about 13 s,
since its service repository is already built. A Pod on illumos is Ready
about 20 seconds after it is scheduled, and zones of different Pods are
made in parallel: in the cast two replicas and a Linux Pod are Ready in
26 s. A pool of booted spare zones would cut this further, but the address
and the caps of a zone are fixed when it boots, so the spares would have to
be reconfigured and rebooted anyway; the clone is the simpler choice. When
the last container of a Pod ends, the zone is halted, uninstalled and
deleted a few seconds later, unless a restarted container claims it first.

**Filesystem and process.** The image is unpacked in the global zone as
before. Once the zone runs, the agent mounts the image's filesystem into
it over lofs at `/unc/<run>/root`, with the zone's own `/dev` (only the
devices a zone may have, not the host's) and the host's `/lib` and
`/usr/lib` read-only when the image has none. The agent binary itself is
mounted read-only at `/unc/bin/uncontained-agent`, and the container is
started with `zlogin <zone> /unc/bin/uncontained-agent zone-exec
/unc/<run>.json`: inside the zone the agent reads the command, environment
and working directory from that file (written with mode 0600 and removed
on reading), records its pid, chroots into the image and replaces itself
with the entrypoint. Environment values, Secrets included, therefore never
appear in a process's arguments. zlogin passes the output and the exit
code through; since it does not pass signals on, stopping a container
signals the recorded pid directly.

**Network.** Each zone has exclusive IP: a VNIC on the etherstub
`uncstub0` with an address from the machine's pod CIDR (10.250.0.0/24 by
default, `-pod-cidr` to change it), whose first address belongs to the
global zone, which routes for the zones (`ipv4-forwarding`). The agent
reports the CIDR in `status.podCIDR` of its Machine, the node provider
picks a free address for each Pod from it and passes it in the Run's
`spec.podIP` (so that the downward API sees the right address before the
container starts), and the agent reports the address it gave the zone in
`status.podIP`. Two Pods on one machine can now listen on the same port,
which processes, chroots and jails sharing the host's stack could not.
Other hosts need a route to the pod CIDR through the machine. On the stand
that was not a plain route: kube-ovn delivers to a virtual machine only
the addresses it assigned to it and dropped both routed packets and
IP-in-IP. What worked is a VXLAN link between the Linux host (`ip link add
... type vxlan`) and the global zone (`dladm create-overlay -e vxlan -s
direct` with varpd and a VNIC over the overlay, since an overlay link takes
no address itself), with the route to 10.250.0.0/24 over it and the
global zone's routes to the Linux pod and service ranges back
(`hack/stand/zones-vxlan.sh`). Shared IP was not needed.

**Limits.** The provider sums the containers' CPU and memory limits (a
resource that some container does not limit stays uncapped) and passes
them in `spec.limits`; the zone gets `capped-cpu` with `ncpus` (500m
becomes 0.5, `zone.cpu-cap` 50) and `capped-memory` with `physical` and
`swap` both set to the memory limit. The cap applies to the whole zone,
its few service processes included, so a very small memory limit would
need room for them as well.

**Exec.** `kubectl exec` into a zone goes the same way as the
container's entrypoint: the agent writes a 0600 spec with the command, the
container's environment and working directory into the zone and runs
`zlogin <zone> /unc/bin/uncontained-agent zone-exec <spec>`, which chroots
into the container's filesystem and becomes the command. The environment
therefore never appears in process arguments, and zlogin, which passes on
none of the agent's environment, does not need to. With `-t`, zone-exec
opens the pseudo-terminal inside the zone and carries its bytes over
zlogin's pipes; `zlogin -i`, which opens one itself, drops the last output
of a short command. The terminal keeps the size it had at the start, and
the exit code comes back in both modes. The zone's name is in the Run's
`status.sandbox`, and the command reaches the agent through the same tunnel
as on the other systems.

### Stand and results

The stand is one Debian virtual machine that runs `deploy/module/stand.sh`
in single-host mode (the core on its address, the stock module, one Linux
node with containerd), `unc-node-provider` as a systemd unit, and agents on
four virtual machines (FreeBSD 15.0, OmniOS r151060, OpenBSD 8.0,
NetBSD 10.1), started as root. macOS and Windows are GitHub-hosted runners
of the `stand-agent` workflow, joined through a Cloudflare quick tunnel
with their job's OIDC token (see [github-oidc.md](github-oidc.md); the core
gets the AuthenticationConfiguration through `CORE_ARGS`).

All Pods use one image index, `ghcr.io/tym83/unc-hello`, built natively for
every system by `images.yaml`; the node pulls the variant for its own OS.

| OS | machine | node | isolation | Pod | logs | Service endpoint | exec |
|---|---|---|---|---|---|---|---|
| Linux | Debian 13 VM | kubelet, containerd | container | Running | yes | yes | yes |
| FreeBSD | 15.0 VM | unc-node-provider | jail | Running | yes | yes | yes |
| illumos | OmniOS r151060 VM | unc-node-provider | chroot | Running | yes | yes | yes |
| OpenBSD | 8.0 VM | unc-node-provider | process | Running | yes | yes | yes |
| NetBSD | 10.1 VM | unc-node-provider | process | Running | yes | yes | yes |
| macOS | GitHub runner, arm64 | unc-node-provider | process | Running | yes | not reachable from the stand | yes |
| Windows | GitHub runner, Server | unc-node-provider | process | Running | yes | not reachable from the stand | yes |

The Service check: a Service whose selector matches Pods on Linux,
FreeBSD, illumos, OpenBSD and NetBSD gets one EndpointSlice with five
endpoints (the Linux pod's address and the four machines' addresses), and
twenty requests from the Linux host to its ClusterIP are answered by all
five systems; the unchanged kube-proxy forwards to the machines'
addresses like to any pod. The runners' Pods have their runners'
addresses, which the stand cannot reach, so they are left out of the
Service; their logs still come through the provider.

This stand ran before zones existed, so illumos ran its Pod with chroot.
Zones were checked afterwards on a stand of their own, with a Linux node
and an OmniOS machine: there a Service over a Linux Pod and two replicas
in two zones gets three endpoints (the Linux Pod's address and the two
zones' addresses from 10.250.0.0/24), and thirty requests to its ClusterIP
from the Linux host are answered by all three (see the cast `16b`).

### Conformance subset

The upstream e2e tests use agnhost and busybox images, which have no
FreeBSD or illumos builds, so the full suite cannot run on these Nodes.
`hack/pods-check.sh` mirrors the applicable tests of `test/e2e/common/node`
with `unc-hello` (`-once`, `-env`, `-cat`, the last reading paths below
`$UNC_ROOTFS` when it is set, and `-exit`, `-tty`, `-access-log` for the
streams) and runs them on each OS, Linux included as
the reference:

| OS | node | run | fail | logs | env-cm | env-sec | env-dw | expand | vol-cm | vol-sec | vol-dw | delete | exec | exec-tty | port-fwd | attach |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| linux | kubelet, containerd | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS |
| freebsd | provider, jail | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS |
| illumos | provider, chroot | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS |
| openbsd | provider, process | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS |
| netbsd | provider, process | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS |
| darwin | provider, process | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS |
| windows | provider, process | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS |

The checks are: a Pod runs to completion (`run`); a failing container
fails the Pod with its exit code (`fail`); `kubectl logs` (`logs`); a
ConfigMap and a Secret as environment variables (`env-cm`, `env-sec`);
the downward API as environment: pod name, namespace, pod IP, node name
(`env-dw`); composed variables `$(A)-$(B)` (`expand`); a ConfigMap, a
Secret and the downward API (pod name, labels) as volumes (`vol-cm`,
`vol-sec`, `vol-dw`); and deleting a Pod (`delete`). The kubelet streams
are checked against a serving Pod per OS: `kubectl exec` without a
terminal returns the output and the exit code 3 of `/unc-hello -exit 3`
(`exec`); `kubectl exec -it` runs `/unc-hello -tty`, which reports a
terminal on stdin and stdout (`exec-tty`); `kubectl port-forward` to port
8080 answers an HTTP request (`port-fwd`); and `kubectl attach` shows the
request in the main process's log (`attach`).

Before the tunnel, the provider answered these four with 501 on every
system but Linux (the same stand, the provider of the previous version):

| OS | exec | exec-tty | port-fwd | attach |
|---|---|---|---|---|
| linux | PASS | PASS | PASS | PASS |
| freebsd, illumos, openbsd, netbsd, darwin, windows | FAIL (501) | FAIL (501) | FAIL (501) | FAIL (501) |

The remaining eleven checks passed before as they do now.

With zones the script gained two checks: `limits`, a Pod with CPU and
memory limits runs to completion (on illumos in a capped zone), and `iso`,
the isolation that the agent reports to the container in
`UNC_ISOLATION`, compared with the expected one given in `ISO`. On the
stand of the zones work (one Debian VM with the core, the module and a
Linux node, one OmniOS VM) the full set passed on Linux and on illumos
both with zones and with the chroot fallback (`-disable-zones`); there
the illumos Pod's address is its zone's (`env-dw` with 10.250.0.2), and
with chroot it is the machine's:

| OS | node | run | fail | logs | env-cm | env-sec | env-dw | expand | vol-cm | vol-sec | vol-dw | delete | limits | iso |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| linux | kubelet, containerd | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | |
| illumos | provider, zone | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS (zone) |
| illumos | provider, chroot | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS | PASS (chroot) |

With exec on the provider the same stand runs the four stream checks as
well. On Linux and on illumos with zones all seventeen checks pass: in the
zone, `exec` returns the exit code 3, `exec-tty` reports a terminal on
stdin and stdout, `port-fwd` reaches the zone's own address, and `attach`
shows the request from the global zone.

### Casts

- **Two modules** (`r7-05-two-modules`): the ResourceDelegation and the units,
  the Machines of six systems, the Nodes of two kinds with their kubelet
  versions and runtimes, their Leases, one Deployment spread by the
  unchanged scheduler over all nodes, and the Runs owned by its Pods.
- **Pods on every OS** (`r6-04-pods-on-every-os`): `kubectl run` with a node
  selector per OS, the Pods Ready on every system, their logs, a Service
  answered by five systems, and `kubectl exec` refused with the provider's
  501 (recorded before the tunnel).
- **Zones on illumos** (`r6-05-illumos-zones`): the illumos node with
  isolation `zone` and its pod CIDR, two replicas with limits and a Linux
  Pod Ready in 26 s, one zone per Pod cloned from the template with its
  VNIC, address and caps, both replicas listening on port 8080 of one
  machine, a Service answered by the Linux Pod and both zones, and the
  zones removed with their Pods.
- **Exec everywhere** (`r6-06-exec-everywhere`): the tunnel's APIService,
  `kubectl exec` with its exit code on all seven systems, `exec -it` on a
  pty and on a Windows pseudo console, stdin, the host's own programs next
  to a process-isolated Pod, and `port-forward` and `attach` to the macOS
  and Windows runners behind NAT.

## Upstreaming

The pieces map onto upstream changes of modest size:

1. **APIService for resources of the legacy group.** Either a
   `spec.resources` list on APIService, valid only for `group: ""`, or a
   separate `ResourceDelegation`-like API in `apiregistration.k8s.io`. The
   aggregator would register the proxy per resource and merge legacy
   discovery, as `pkg/delegation` does in a wrapper.
2. **A remote availability controller for the generic control plane** that
   resolves services the way the configured `ServiceResolver` does (DNS),
   instead of disabling it.
3. **A pod and node getter for `GenericConfig`**, used by both TokenRequest
   and the service account token authenticator, so that tokens can be
   bound to pods served by a module (`pkg/delegation/token.go` and
   `tokengetter.go` do it from the outside today).
4. **Admission state for a module.** Today a mirror copies namespaces,
   service accounts, webhooks, admission policies and quotas. Upstream, a
   module's kube-apiserver could read them from the core directly: an
   informer factory pointed at the core for these resources, the way the
   webhook authenticator already points it at the core for TokenReview.
   That would also remove the UID translation.
5. **The generic sample's options:** the in-cluster issuer and the
   requestheader flags are ordinary flags; the sample could default them for
   a control plane that expects modules.
