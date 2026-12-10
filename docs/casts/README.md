# Casts

Each recording has a `.cast` (asciinema), a `.gif` and the plain text
(`.txt`) here; the scripts that make them are in `hack/demo/` under the
same names. They are numbered by the rungs of the article: from a generic
control plane to containers as a per-OS capability and a core with a
removable module.

[Русская версия](README.ru.md)

### Everything at once

| Cast | What it proves |
|---|---|
| [00-everything](00-everything.gif) | one stand, one recording: the core alone, the container module and the node provider installed, machines on ten systems, one Deployment with a Pod on each of nine machines, eight systems with Android, exec into a jail and a zone, a container and Chrome moving, the module removed while Programs keep running |
| [00-omnios-zone-console](../img/00-omnios-zone-console.gif) | the OmniOS serial console while that demo runs: the Pod's zone with its own address and unc-hello running inside it |

### Rung 1: a generic core

| Cast | What it proves |
|---|---|
| [r1-01-api-resources](r1-01-api-resources.gif) | the generic control plane serves Machines, Programs and Runs, and no Pods, Nodes or Services |
| [r1-02-gc](r1-02-gc.gif) | the stock garbage collector of the core deletes a Program's Runs, and the agents stop the processes |

### Rung 3: any OS is a machine

| Cast | What it proves |
|---|---|
| [r3-01-machines](r3-01-machines.gif) | one agent joins nine machines on eight operating systems to the same control plane |
| [r3-02-hello](r3-02-hello.gif) | one kubectl apply runs the same job on every operating system |
| [r3-03-platforms](r3-03-platforms.gif) | each machine gets the best build it can run: native where it exists, WebAssembly elsewhere |
| [r3-04-cross-compile](r3-04-cross-compile.gif) | the agent cross-compiles for twelve targets, and the log shows where the stock apiserver build stops |

### Rung 4: workloads move

| Cast | What it proves |
|---|---|
| [r4-01-wasm-move](r4-01-wasm-move.gif) | a WebAssembly job moves Plan 9 -> Windows -> macOS -> illumos and keeps counting from its checkpoint |
| [r4-02-reschedule](r4-02-reschedule.gif) | when a laptop goes away, the controller moves its Run to FreeBSD, which resumes from the last checkpoint |

### Rung 5: an application is the unit

| Cast | What it proves |
|---|---|
| [r5-01-chrome](r5-01-chrome.gif) | Google Chrome is a Program whose state is its open tabs, and the tabs move from macOS to Windows |
| [r5-02-chrome-android](r5-02-chrome-android.gif) | the tabs move from Linux to Chrome on Android and back; on the phone they are read through Wireless debugging |

### Rung 6: containers are a per-OS capability

| Cast | What it proves |
|---|---|
| [r6-01-image](r6-01-image.gif) | one OCI image index with native variants: each machine pulls and runs the one for its own OS |
| [r6-02-portability-matrix](r6-02-portability-matrix.gif) | the same image runs on every operating system of the stand, natively or as WebAssembly |
| [r6-03-container-move](r6-03-container-move.gif) | a container keeps the data in its volume while it moves Linux -> FreeBSD -> Windows -> illumos |
| [r6-04-pods-on-every-os](r6-04-pods-on-every-os.gif) | the same image runs as a Pod on seven systems: containerd on Linux, a jail on FreeBSD, processes elsewhere, behind one Service |
| [r6-05-illumos-zones](r6-05-illumos-zones.gif) | Pods on illumos run in non-global zones with their own addresses and capped CPU and memory |

### Rung 7: a core and a removable module

| Cast | What it proves |
|---|---|
| [r7-01-core-alone](r7-01-core-alone.gif) | the core alone: no pods, nodes or services, and few processes |
| [r7-02-install-module](r7-02-install-module.gif) | one kubectl apply installs the stock container module behind the core |
| [r7-03-workloads](r7-03-workloads.gif) | unmodified kubelet, scheduler, controller manager and kubectl work through the core |
| [r7-04-remove-module](r7-04-remove-module.gif) | removing the module takes Pods and Services away while the core and its Programs keep running |
| [r7-05-two-modules](r7-05-two-modules.gif) | two implementations of the Pod API side by side: the stock kubelet and unc-node-provider |

### Ports

| Cast | What it proves |
|---|---|
| [p-01-apiserver-everywhere](p-01-apiserver-everywhere.gif) | the control plane with embedded etcd runs on FreeBSD, OpenBSD, NetBSD and illumos |
| [p-02-plan9-control-plane](p-02-plan9-control-plane.gif) | the control plane runs on 9front, and agents of Linux and Plan 9 join it |
