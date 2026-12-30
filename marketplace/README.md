# The catalog

*Русская версия: [README.ru.md](README.ru.md)*

A Cozystack catalog with uncontained: the control plane with its first machines,
this handbook, the lab, and a workbench that orders all three. How to connect it,
order from it and remove it is in [INSTALL.md](../INSTALL.md). This page describes
what an order creates, and how to work on the catalog.

## Uncontained

An order called `demo` creates these objects in the namespace of the tenant:

| Object | What it is |
|---|---|
| Deployment `uncontained-demo` | one pod: the control plane with its etcd, and the gateway that the Service leads to |
| Service `uncontained-demo` | port 443 of the gateway; with `external: true` it gets an external address |
| Ingress `uncontained-demo` | with `host`: the public name, and a certificate from cert-manager |
| StatefulSet `uncontained-demo-linux` | the Linux machines `linux-0`, `linux-1` and so on, one pod each |
| Secret `uncontained-demo-admin-kubeconfig` | `admin.conf` for outside the cluster, `admin.svc` for inside it, and `token` |
| Secret `uncontained-demo-keys` | the certificate authority, the key that signs the tokens, and the token of the administrator |
| PersistentVolumeClaim `uncontained-demo` | with `storageClass`: the data of etcd |

No pod is privileged or has access to the API of the cluster it runs in. The
gateway serves the console and passes every other request to the control
plane, which checks its token and permissions.

| Value | Default | |
|---|---|---|
| `host` | | name under which machines outside the cluster reach the control plane |
| `tls` | `true` | get a certificate for the host from cert-manager |
| `ingressClassName` | that of the tenant | |
| `external` | `false` | give the Service an external address |
| `address` | | that address, or a DNS name for it |
| `storageClass` | | keep the data on a volume of this class |
| `size` | `1Gi` | size of the volume |
| `linuxMachines` | `2` | from 0 to 10 |
| `resources`, `machineResources` | | requests and limits of the control plane, and of each Linux machine |

### Which certificate a machine sees

An agent refuses a control plane whose certificate it cannot verify, and so does
the browser tab. What they see depends on the way in:

| Way in | Certificate | Join link |
|---|---|---|
| `host` | that of the ingress, publicly trusted | has no CA |
| `external` and `address` | that of the control plane, signed by its own CA | carries the CA |
| inside the cluster, `https://uncontained-demo.tenant-example.svc` | the same | carries the CA |

A link with the CA is enough for an agent on any system. A browser cannot take
a CA from a link, so for browser tabs and phones order it with `host`.

### What a new pod means

The Secret with the keys outlives the pod, so the kubeconfig stays valid. The
data do not, unless there is a volume. Without one, a new pod starts with an
empty etcd: Machines, Programs, Runs and the tokens in the join links are gone.
The Linux machines get new tokens within seconds and join again. Other machines
have to be given new links.

### What the Linux machines may do

Each has a token of its own, with which it can write its own Machine and Lease and
the status of its Runs. The token of the administrator is in a second container of
the pod, which enrolls the machine, and the programs on the machine cannot
read it. The machine is an Alpine Linux without root, and a program sees its file
system.

## The handbook and the lab

Both are static files behind nginx, without cookies and without requests to other
sites. The lab needs a browser with WebAssembly. It downloads about 15 MB and
sends nothing back.

## The workbench

The workbench creates one Flux HelmRelease for each part. Its values `host`,
`external`, `address`, `storageClass` and `linuxMachines` are those of the control
plane, `labHost` and `handbookHost` publish the other two, and `lab: false` or
`handbook: false` leaves one out. Deleting it deletes the parts.

## Working on the catalog

```sh
cd marketplace
make gen      # write the ApplicationDefinitions after a change of a schema
make check    # stage the catalog, check it, and see each check fail on a broken one
```

[`tools/sandbox-e2e.sh`](../tools/sandbox-e2e.sh) installs the applications in a
namespace and checks what this page says about them. The workflow
[`catalog.yml`](../.github/workflows/catalog.yml) does it in kind for every pull
request, and [`publish.yml`](../.github/workflows/publish.yml) publishes the
catalog, the images and the charts of a release.
