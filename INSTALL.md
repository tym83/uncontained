# Installing uncontained

*Русская версия: [INSTALL.ru.md](INSTALL.ru.md)*

uncontained is a Kubernetes API whose members are ordinary computers. Instead
of Nodes and Pods it has Machines, Programs and Runs, so a laptop, a FreeBSD
server, a phone and a browser tab can belong to one cluster. This page shows
how to install it and how to join the first machines. What it can do then is in
the [README](README.md).

## What you will get

- **Uncontained**: the control plane with a web console, and as many Linux
  machines as you ask for. Other computers join it with a link.
- **Uncontained Handbook**: this documentation as a website.
- **Uncontained Lab**: five exercises that run in the browser. The control plane
  and the machines are in the page, so nothing has to be installed first.
- **Uncontained Workbench**: the three above, ordered as one application.

| | Cozystack | Any Kubernetes | Your own computer |
|---|---|---|---|
| Uncontained | yes | yes | yes, as [two programs](#on-your-own-computer) |
| Handbook | yes | yes | read it on [GitHub Pages](https://tym83.github.io/uncontained/handbook/) |
| Lab | yes | yes | open it on [GitHub Pages](https://tym83.github.io/uncontained/lab/) |
| Workbench | yes | no: it orders its parts from the Cozystack catalog, so install them one by one | no |

The control plane is one unprivileged pod. With its default values it requests
60m CPU and 416 MiB of memory, and each Linux machine another 15m and 48 MiB. A
control plane without load uses about 230 MiB. It needs no disk unless you
[give it a volume](#keeping-the-data).

## In Cozystack

### What has to be there

- Cozystack 1.7.1 or newer. That is the first version whose `cozypkg`
  checks the signature of a catalog.
- For the first step, administrator access to the Cozystack cluster. After that,
  tenants order the applications themselves, with the kubeconfig of the tenant or
  the role `super-admin` in it. The role `admin` covers only the applications
  that come with Cozystack.
- On the administrator's computer: `cozypkg`, `helm` and the
  [`flux` command](https://fluxcd.io/flux/installation/#install-the-flux-cli),
  with which `cozypkg` downloads catalogs, and
  [`cosign`](https://docs.sigstore.dev/cosign/system_config/installation/), with
  which it verifies them.

KubeVirt and a tenant Kubernetes cluster are not needed.

### Getting cozypkg

`cozypkg` is attached to the releases of Cozystack. On Linux:

```sh
cozystack=v1.8.1
file=cozypkg-linux-amd64.tar.gz   # or cozypkg-linux-arm64.tar.gz
curl -fsSLO "https://github.com/cozystack/cozystack/releases/download/$cozystack/$file"
curl -fsSLO "https://github.com/cozystack/cozystack/releases/download/$cozystack/cozypkg-checksums.txt"
sha256sum --check --ignore-missing cozypkg-checksums.txt
tar -xzf "$file" cozypkg
sudo install -m 0755 cozypkg /usr/local/bin/
```

On macOS the file is `cozypkg-darwin-arm64.tar.gz` (or `-amd64` on an Intel
Mac), and the checksum is verified with
`shasum -a 256 --check --ignore-missing cozypkg-checksums.txt`.

### Connecting the catalog

The administrator does this once:

```sh
cozypkg tap oci://ghcr.io/tym83/uncontained/catalog:v0.3.1 \
  --certificate-identity https://github.com/tym83/uncontained/.github/workflows/publish.yml@refs/heads/main \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

`tap` verifies the signature and registers the catalog, but installs nothing. To
put its four applications on the menu of the tenants, create a `Package`:

```bash
kubectl apply -f - <<EOF
apiVersion: cozystack.io/v1alpha1
kind: Package
metadata:
  name: uncontained.apps
spec:
  variant: default
EOF
```

`cozypkg add uncontained.apps` creates the same object and asks for the variant in
the terminal. There is one, so press Enter:

```
PackageSource: uncontained.apps
Available variants:
  1. default
Select variant [1]:
```

`cozypkg` 1.8.1 can also ask about packages of the platform itself that this catalog does not need, such as `cozystack.keycloak`, and Enter installs them. If you see such a question, press Ctrl-C: nothing is created before the last answer. The manifest of the `Package` asks nothing.

The catalog is connected when these four are listed:

```console
$ kubectl get applicationdefinitions -o name | grep uncontained
applicationdefinition.cozystack.io/uncontained
applicationdefinition.cozystack.io/uncontained-handbook
applicationdefinition.cozystack.io/uncontained-lab
applicationdefinition.cozystack.io/uncontained-workbench
```

The API server of Cozystack then restarts to learn the new kinds, which takes up to three minutes. Until it is done, an order can fail with `no matches for kind`. Wait for it:

```bash
until kubectl api-resources --api-group=apps.cozystack.io 2>/dev/null | grep uncontained; do sleep 5; done
kubectl -n cozy-system rollout status deployment/cozystack-api
```

### Ordering it as a tenant

In the dashboard, open the marketplace of your tenant, find **Uncontained** under
**Infrastructure Research**, give it a name and press **Deploy**. The same as a
manifest:

```sh
kubectl apply -f - <<'YAML'
apiVersion: apps.cozystack.io/v1alpha1
kind: Uncontained
metadata:
  name: demo
  namespace: tenant-example
spec:
  host: uncontained.example.org   # a name that leads to the ingress of your tenant
  linuxMachines: 2
YAML
```

Everything that belongs to the order is called `uncontained-demo`: the type of
the application, then the name you gave it. It is ready when its pod is:

```sh
kubectl -n tenant-example rollout status deployment/uncontained-demo
```

Now open `https://uncontained.example.org`. The console asks for a token, which
is in the key `token` of the Secret `uncontained-demo-admin-kubeconfig`. The
dashboard shows that Secret with the application, and so does kubectl:

```sh
kubectl -n tenant-example get tenantsecret uncontained-demo-admin-kubeconfig \
  -o go-template='{{.data.token | base64decode}}'
```

The same Secret has a kubeconfig in the key `admin.conf`:

```sh
kubectl -n tenant-example get tenantsecret uncontained-demo-admin-kubeconfig \
  -o go-template='{{index .data "admin.conf" | base64decode}}' > uncontained.kubeconfig
kubectl --kubeconfig uncontained.kubeconfig get machines
```

Without `host` the application has only a Service. Then use it through
[a port-forward](#on-any-kubernetes), which takes the rights of a platform administrator.

### Updating and removing

To update, `tap` the new version. A connected catalog stays at the version that
was tapped until you do. The ordered applications are then upgraded in place,
and the control plane starts a new pod: read [what that means for the
data](#keeping-the-data) first.

To remove an ordered application, delete it in the dashboard, or with
`kubectl -n tenant-example delete uncontained demo`. Its keys and its volume go
with it. What stays is the Secret `uncontained-demo-tls`, in which cert-manager
keeps the certificate for the host, and which a new order with the same name uses
again. The agents on other computers keep trying to connect until you stop them.

To remove the catalog, delete the ordered applications first, because nothing
manages them once it is gone. Then:

```sh
cozypkg del uncontained.apps
cozypkg untap uncontained.apps
```

## On any Kubernetes

The same charts are published for Helm. They create no cluster-wide objects,
and their pods meet the `restricted` Pod Security Standard.

```sh
helm install uncontained oci://ghcr.io/tym83/uncontained/charts/uncontained --version 0.3.1 \
  --namespace uncontained --create-namespace --wait
```

Open a way in, and take the kubeconfig for it. It trusts the certificate that
the control plane has made for itself:

```sh
kubectl -n uncontained port-forward service/uncontained 8443:443 &
kubectl -n uncontained get secret uncontained-admin-kubeconfig \
  -o go-template='{{index .data "admin.svc" | base64decode}}' > uncontained.kubeconfig
kubectl --kubeconfig uncontained.kubeconfig config set-cluster uncontained --server https://127.0.0.1:8443
```

```console
$ kubectl --kubeconfig uncontained.kubeconfig get machines
NAME      OS      ARCH    READY   RTT-MS   AGE
linux-0   linux   amd64   True    4        21s
linux-1   linux   amd64   True    4        20s
```

The console is at <https://127.0.0.1:8443>. Your browser does not know the
certificate and warns you about it.

Computers outside the cluster need an address that they can reach. There are two
ways to give them one:

- **Through an ingress**, with a publicly trusted certificate. This is the way to
  take for phones and browser tabs. It is written for ingress-nginx and
  cert-manager:

  ```sh
  helm upgrade uncontained oci://ghcr.io/tym83/uncontained/charts/uncontained --version 0.3.1 \
    --namespace uncontained --reuse-values \
    --set host=uncontained.example.org,ingressClassName=nginx,_cluster.issuer-name=letsencrypt-prod
  ```

  `_cluster.issuer-name` is the name of your ClusterIssuer.
- **Through a load balancer**, where the machines see the certificate of the
  control plane itself. Their join links carry its CA, so nothing has to be
  installed on them. Set `external=true` and `address=192.0.2.10`, the address or
  DNS name of the balancer, which has to be in the certificate.

The lab and the handbook are charts too:

```sh
helm install uncontained-lab oci://ghcr.io/tym83/uncontained/charts/uncontained-lab --version 0.3.1 --namespace uncontained --wait
helm install uncontained-handbook oci://ghcr.io/tym83/uncontained/charts/uncontained-handbook --version 0.3.1 --namespace uncontained --wait
kubectl -n uncontained port-forward service/uncontained-lab 8080:80
```

The lab is then at <http://127.0.0.1:8080/lab/>. Both charts take `host`,
`ingressClassName` and `_cluster.issuer-name` too.

`helm uninstall uncontained uncontained-lab uncontained-handbook --namespace uncontained`
removes everything, the volume included, except the Secret `uncontained-tls` that
cert-manager makes for a host.

### Keeping the data

The certificate authority and the token of the administrator are in a Secret, so
your kubeconfig works for as long as the application exists. The Machines,
Programs and Runs, and the tokens in the join links, are in the etcd inside the
pod. Without a volume they are lost whenever the pod is replaced: during an
update, when a value changes, or when its node goes away. The Linux machines of
the application join again by themselves, and every other machine needs a new
link.

To keep them, name a storage class when you install it. In Cozystack that is
`storageClass: replicated` in the order, and with Helm `--set storageClass=standard`,
whatever `kubectl get storageclass` shows you. Adding a volume later starts with
an empty one.

## On your own computer

The control plane is one program with etcd inside it, and needs neither
Kubernetes nor root. There are builds for Linux, FreeBSD, OpenBSD, NetBSD and
illumos. The following was run on Linux:

```sh
version=v0.3.1
base=https://github.com/tym83/uncontained/releases/download/$version
for program in uncontained-apiserver uncontained-agent kubectl-uncontained; do
  curl -fsSLO "$base/$program-linux-amd64"
done
curl -fsSLO "$base/SHA256SUMS"
sha256sum --check --ignore-missing SHA256SUMS
for program in uncontained-apiserver uncontained-agent kubectl-uncontained; do
  sudo install -m 0755 "$program-linux-amd64" "/usr/local/bin/$program"
done
```

Start it. `--tls-san` takes the names and addresses under which other machines
reach this computer, separated by commas:

```sh
uncontained-apiserver --data-dir data --embedded-etcd-dir etcd --tls-san 192.0.2.10
```

In another terminal in the same directory:

```sh
export KUBECONFIG=$PWD/data/admin.kubeconfig
kubectl wait --for=create namespace/uncontained-system --timeout=60s
kubectl get machines
```

The plugin works because kubectl looks for programs called `kubectl-…` in `PATH`.
To remove all of it, stop the programs and delete `data` and `etcd`.

macOS and Windows have the agent and the plugin, but no build of the control
plane. Run it in a container there:

```sh
docker run -d --name uncontained -p 6443:6443 -v uncontained-data:/data \
  ghcr.io/tym83/uncontained-apiserver:v0.3.1 --tls-san 192.0.2.10
docker cp uncontained:/data/pki/admin.kubeconfig .
```

## Joining machines

A machine joins with a link, which holds the address of the control plane, its
CA when that is needed, and a token for this one machine. Make the link where you
have the kubeconfig and the plugin, or in the console:

```sh
kubectl uncontained join laptop --server https://192.0.2.10:6443 > laptop.join
```

`--server` is the address that the machine will use. Leave it out when it is the
one in your kubeconfig. The link is as good as a password, so move the file the
way you would move a private key. On the machine:

```sh
uncontained-agent -join-file laptop.join
```

```console
2026/12/30 08:19:51 uncontained-agent v0.2.0 on linux/amd64, machine laptop, server https://uncontained-own:6443
2026/12/30 08:19:51 machine laptop registered: linux/amd64 Ubuntu 24.04.5 LTS, Linux 6.8.0-155-generic, capabilities [container:linux/amd64;isolation=chroot wasm exec]
2026/12/30 08:19:51 tunnel: 404 Not Found: 404 page not found
```

The last line is normal: the tunnel serves `kubectl exec` for Pods, which only a
control plane with [the container module](docs/resource-delegation.md) has.

The agent only makes outgoing HTTPS connections, so the machine may be behind a
router. It runs programs as the user who started it. These are the files of
the release, and the systems on which they have been recorded:

| System | File | Recorded on |
|---|---|---|
| Linux | `uncontained-agent-linux-amd64`, `-arm64`, `-riscv64` | Ubuntu 24.04, Alpine 3.23, [Debian 13](docs/casts/r3-01-machines.txt) |
| macOS | `uncontained-agent-darwin-arm64`, `-amd64` | [macOS 26](docs/casts/r3-01-machines.txt) |
| Windows | `uncontained-agent-windows-amd64.exe`, `-arm64.exe` | [Windows Server 2025](docs/casts/r3-01-machines.txt) |
| FreeBSD | `uncontained-agent-freebsd-amd64` | [FreeBSD 15.0](docs/casts/r3-01-machines.txt) |
| OpenBSD | `uncontained-agent-openbsd-amd64` | [OpenBSD 8.0](docs/casts/r3-01-machines.txt) |
| NetBSD | `uncontained-agent-netbsd-amd64` | [NetBSD 10.1](docs/casts/r3-01-machines.txt) |
| illumos | `uncontained-agent-illumos-amd64` | [OmniOS r151060](docs/casts/r3-01-machines.txt) |
| Plan 9 | `uncontained-agent-plan9-amd64`, `-386` | [9front](docs/casts/r3-01-machines.txt) |
| Android | `uncontained-agent.apk` | [Android 14](docs/android.md) |
| A browser tab | nothing: open the console and press **Make this tab a machine** | Chromium 160 |

On macOS, a program downloaded with a browser is quarantined. Downloaded with
`curl`, it starts. On Android the app scans the link as a QR code, which `join --qr`
prints; [the page about Android](docs/android.md) has the steps. A tab on a phone
or on another computer joins without the token of the administrator: make a join
link in the console, and open the address below it there.

See that the machine works, and give it something to do:

```console
$ kubectl get machines
NAME     OS      ARCH    READY   RTT-MS   AGE
laptop   linux   amd64   True    3        9s
$ kubectl apply -f https://raw.githubusercontent.com/tym83/uncontained/v0.3.1/examples/hello.yaml
program.uncontained.dev/hello created
$ kubectl uncontained output hello-laptop
Linux laptop 6.8.0-155-generic #155-Ubuntu SMP PREEMPT_DYNAMIC Wed Dec  2 12:32:28 UTC 2026 x86_64 x86_64 x86_64 GNU/Linux
hello from Linux
```

To take a machine away, stop its agent, then delete the Machine and the account
that its link belongs to:

```sh
kubectl delete machine laptop
kubectl -n uncontained-system delete serviceaccount machine-laptop
```

## When it does not work

**`namespaces "uncontained-system" not found` from `kubectl uncontained join`, or
`the server doesn't have a resource type "machines"`.** The control plane has
started, but has not created its kinds yet. That takes about 15 seconds on a
computer of your own. Wait for it with
`kubectl wait --for=create namespace/uncontained-system --timeout=60s`. In a
cluster the pod is not ready until this is done.

**A machine that had joined is `False` under READY, and its agent prints
`401 Unauthorized`.** The control plane has lost its data, because its pod was
replaced and it has no volume. `kubectl get machines` shows only the `linux-…`
machines. Make a new link, and see [Keeping the data](#keeping-the-data).

**The agent prints `x509: certificate is valid for …, not …`.** The machine uses
an address that is not in the certificate. Set `host` or `address` in a cluster,
or `--tls-san` on a computer of your own. There the certificate is made once:
stop the control plane, delete `data/serving.crt` and `data/serving.key`, and
start it with the new names.

**The agent prints `x509: certificate signed by unknown authority`.** The link was
made with `--no-ca`, but the machine sees the certificate of the control plane
itself. Make the link without that flag.

**The pod is not created.** `kubectl -n tenant-example get events --field-selector
type=Warning` says why. `exceeded quota` means that the limits do not fit into the
quota of the tenant. The control plane asks for a limit of 1 CPU, which you can
lower with `resources`: it has been run with 400m, and then takes about 40 seconds
to start instead of 10.

**`tap` fails with `executable file not found in $PATH`.** `cozypkg` calls `flux`,
`helm` and `cosign`. Install the one that it names.
