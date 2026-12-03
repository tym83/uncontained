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
  group: ""            # only the legacy group is supported
  version: v1
  resources: [pods, nodes, services, endpoints, persistentvolumes,
              persistentvolumeclaims, replicationcontrollers, podtemplates,
              limitranges, componentstatuses, bindings]
  service: {namespace: kube-system, name: unc-mod-api, port: 6443}
  caBundle: <base64 PEM>
status:
  conditions: [{type: Available, status: "True"}]
```

Installing the module is `kubectl apply` of one ResourceDelegation and one
APIService per workload group-version; removing it is `kubectl delete` of
the same objects. Nothing in the core is restarted.

### The request path

`pkg/delegation` registers a wrapper with `pkg/chain`; the apiserver builds
its chain as `DefaultBuildHandlerChain(chain.Wrap(apiHandler))`
(`staging/src/k8s.io/apiserver/pkg/server/config.go:1036`), so the wrapper
sees a request after authentication, authorization, impersonation, audit and
priority and fairness, with `RequestInfo` and the user in the context. For a
resource request of `core/v1` whose resource is in a ResourceDelegation
whose backend is available, the wrapper proxies the request exactly as the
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
- `unc-module-mirror` (`deploy/module/mirror`) copies namespaces and service
  accounts from the core into the module, because the module's admission
  (NamespaceLifecycle, ServiceAccount, PodSecurity) reads them from its own
  storage; namespace lifecycle stays with the core. When the core deletes a
  namespace, its namespace controller has already deleted the delegated
  objects through the core; the mirror then deletes and finalizes the
  namespace in the module, which has no namespace controller of its own.

kube-controller-manager (without its namespace and garbage collector
controllers, which the core runs), kube-scheduler, kubelet and kube-proxy
are unmodified and use the core's address and the core's CA.

## Stand

`deploy/module/stand.sh` builds everything on one Linux host as systemd
units (`unc-core`, `unc-mod-*`); `.github/workflows/module.yaml` runs it on a
GitHub Actions runner, records the scenes (`deploy/module/demo.sh`), runs
conformance with hydrophone and finally removes the module.

## Results

See the section below, filled from the CI runs; casts and their text are in
[`docs/casts/`](casts/).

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
3. **A pod getter for `GenericConfig`** so that TokenRequest can bind tokens
   to pods served by a module.
4. **Mirrors as a library**: namespaces and service accounts, possibly
   resource quotas (quota admission in the module sees only the module's
   quota objects today).
