# The demo stand

The stand used for the casts runs in a Cozystack tenant; everything is
prefixed `unc-` and lives in `hack/stand/`.

| File | What it does |
|---|---|
| `build.yaml` | build pod with a PVC for caches; also serves `/work/out` to the VMs as `unc-files:8080` |
| `cp.yaml` | the control plane: one pod with the apiserver and embedded etcd on a PVC, a Service, and the GitHub OIDC authentication config |
| `tunnel.yaml` | a Cloudflare quick tunnel that gives the API a public URL with a trusted certificate |
| `disks.sh` | VMDisks for Debian, FreeBSD, OpenBSD, NetBSD, OmniOS and 9front |
| `vms.sh up <os>` | a VMInstance whose cloud-init joins the machine (token from `kubectl uncontained join`) and starts the agent |
| `console.py` | types into a VM's serial console (for systems without cloud-init) |
| `vnctype.py` | types into a VM's VNC console, used for 9front |

Secrets (`admin.kubeconfig`, `ca.crt`) and the kubectl plugin go to
`hack/stand/secrets/` and `hack/stand/bin/`, which git ignores.

Machines outside the cluster join through the tunnel:

- a laptop: `kubectl uncontained join laptop --server https://<tunnel> --no-ca > laptop.join` and `uncontained-agent -join-file laptop.join`;
- GitHub-hosted Windows and macOS runners: `gh workflow run stand-agent`,
  authenticated by their OIDC token (see `github-oidc.md`);
- a phone: see `android.md`.
