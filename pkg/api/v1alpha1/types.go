// Package v1alpha1 holds the uncontained.dev/v1alpha1 API types as plain Go
// structs with JSON tags. They deliberately do not depend on apimachinery,
// so that the agent builds for every GOOS, Plan 9 included.
package v1alpha1

const (
	Group      = "uncontained.dev"
	Version    = "v1alpha1"
	APIVersion = Group + "/" + Version

	// Labels set on Machines by the agent.
	LabelOS       = "uncontained.dev/os"
	LabelArch     = "uncontained.dev/arch"
	LabelHostname = "uncontained.dev/hostname"
	// Labels set on Runs by the controller.
	LabelMachine = "uncontained.dev/machine"
	LabelProgram = "uncontained.dev/program"
	// LabelPodUID is set on Runs that the node provider creates for the
	// containers of a Pod.
	LabelPodUID = "uncontained.dev/pod-uid"

	// SystemNamespace holds the machines' Leases and join ServiceAccounts.
	SystemNamespace = "uncontained-system"

	CapabilityExec = "exec"
	CapabilityWasm = "wasm"
)

// ObjectMeta is the subset of metav1.ObjectMeta the agent needs.
type ObjectMeta struct {
	Name              string            `json:"name,omitempty"`
	Namespace         string            `json:"namespace,omitempty"`
	UID               string            `json:"uid,omitempty"`
	ResourceVersion   string            `json:"resourceVersion,omitempty"`
	Generation        int64             `json:"generation,omitempty"`
	CreationTimestamp string            `json:"creationTimestamp,omitempty"`
	DeletionTimestamp string            `json:"deletionTimestamp,omitempty"`
	Labels            map[string]string `json:"labels,omitempty"`
	Annotations       map[string]string `json:"annotations,omitempty"`
	OwnerReferences   []OwnerReference  `json:"ownerReferences,omitempty"`
}

type OwnerReference struct {
	APIVersion         string `json:"apiVersion"`
	Kind               string `json:"kind"`
	Name               string `json:"name"`
	UID                string `json:"uid"`
	Controller         *bool  `json:"controller,omitempty"`
	BlockOwnerDeletion *bool  `json:"blockOwnerDeletion,omitempty"`
}

type TypeMeta struct {
	APIVersion string `json:"apiVersion,omitempty"`
	Kind       string `json:"kind,omitempty"`
}

type Condition struct {
	Type               string `json:"type"`
	Status             string `json:"status"`
	Reason             string `json:"reason,omitempty"`
	Message            string `json:"message,omitempty"`
	LastTransitionTime string `json:"lastTransitionTime,omitempty"`
}

// Machine is a computer that runs the agent. Cluster-scoped.
type Machine struct {
	TypeMeta   `json:",inline"`
	ObjectMeta `json:"metadata,omitempty"`
	Spec       MachineSpec   `json:"spec,omitempty"`
	Status     MachineStatus `json:"status,omitempty"`
}

type MachineSpec struct {
	// Unschedulable keeps new Runs off the machine.
	Unschedulable bool `json:"unschedulable,omitempty"`
}

type MachineStatus struct {
	OS           string   `json:"os,omitempty"`
	Arch         string   `json:"arch,omitempty"`
	Hostname     string   `json:"hostname,omitempty"`
	OSVersion    string   `json:"osVersion,omitempty"`
	AgentVersion string   `json:"agentVersion,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`
	// Addresses are the machine's own unicast IP addresses, IPv4 first,
	// loopback and link-local ones left out.
	Addresses []string `json:"addresses,omitempty"`
	// PodCIDR is the subnet the machine gives instances that have their
	// own network stack (illumos zones with exclusive IP); the node
	// provider picks a Pod's address from it.
	PodCIDR       string `json:"podCIDR,omitempty"`
	LastHeartbeat string `json:"lastHeartbeat,omitempty"`
	// RTTMilliseconds is the round trip of the last heartbeat to the API.
	RTTMilliseconds int64       `json:"rttMilliseconds,omitempty"`
	Conditions      []Condition `json:"conditions,omitempty"`
}

type MachineList struct {
	TypeMeta `json:",inline"`
	Metadata struct {
		ResourceVersion string `json:"resourceVersion,omitempty"`
	} `json:"metadata,omitempty"`
	Items []Machine `json:"items"`
}

// Program describes work to run on machines. Namespaced.
type Program struct {
	TypeMeta   `json:",inline"`
	ObjectMeta `json:"metadata,omitempty"`
	Spec       ProgramSpec   `json:"spec,omitempty"`
	Status     ProgramStatus `json:"status,omitempty"`
}

type ProgramSpec struct {
	// Selector picks the machines the program may run on.
	Selector *LabelSelector `json:"selector,omitempty"`
	// Replicas, when set, runs that many instances placed on matching
	// machines and moves them when a machine goes NotReady. When unset,
	// one Run per matching machine (like a DaemonSet).
	Replicas *int32 `json:"replicas,omitempty"`
	// Preferred machines get Runs first in replicas mode.
	Preferred []PreferredMachines `json:"preferred,omitempty"`
	// Variants are per-OS commands; a variant without os is the default.
	Variants []Variant `json:"variants,omitempty"`
	// Wasm, when set, is a WebAssembly (WASI preview 1) module that runs
	// unchanged on every machine with the wasm capability.
	Wasm *WasmSpec `json:"wasm,omitempty"`
	// App, when set, is an installed application started by the agent;
	// the Program is placed only on machines that report it.
	App *AppSpec `json:"app,omitempty"`
	// State says how the instance's state is saved and restored when a
	// Run moves between machines.
	State *StateSpec `json:"state,omitempty"`
	// Image is an OCI image reference run by a container driver that
	// matches the image's platform.
	Image string `json:"image,omitempty"`
	// Platforms lists the builds the program has, as "os/arch" (for an
	// image, the platforms of its index; "wasip1/wasm" for a module). A
	// machine is eligible when it can run one of them, and a build that
	// runs natively on it is preferred to one that needs a container
	// driver or a virtual machine.
	Platforms     []string `json:"platforms,omitempty"`
	RestartPolicy string   `json:"restartPolicy,omitempty"`
}

// AppSpec names an installed application, matched against the machine's
// "app:<name>@<major>" capabilities.
type AppSpec struct {
	Name string `json:"name"`
	// MinMajor is the lowest acceptable major version, 0 for any.
	MinMajor int32    `json:"minMajor,omitempty"`
	Args     []string `json:"args,omitempty"`
}

// State adapters.
const (
	// AdapterWasmFile: the wasm module keeps its state in /state/checkpoint.
	AdapterWasmFile = "wasm-file"
	// AdapterChromeCDP: open windows and tabs read and restored over the
	// Chrome DevTools Protocol.
	AdapterChromeCDP = "chrome-cdp"
	// AdapterProfileDir: the app's profile directory, packed and shipped
	// through object storage.
	AdapterProfileDir = "profile-dir"
	// AdapterVolume: the directory an image's process sees as $UNC_STATE,
	// packed as a gzipped tar (at most 64 KiB compressed).
	AdapterVolume = "volume"
)

type StateSpec struct {
	Adapter string `json:"adapter"`
	// IntervalSeconds between checkpoints while running; a final
	// checkpoint is always taken when a Run is moved away.
	IntervalSeconds int32 `json:"intervalSeconds,omitempty"`
	// ObjectStore for adapters whose state is too large for the API.
	ObjectStore *ObjectStoreSpec `json:"objectStore,omitempty"`
}

type ObjectStoreSpec struct {
	Endpoint string `json:"endpoint"`
	Bucket   string `json:"bucket"`
	// SecretName in the Program's namespace with accessKey and secretKey.
	SecretName string `json:"secretName"`
}

type PreferredMachines struct {
	Weight   int32          `json:"weight"`
	Selector *LabelSelector `json:"selector"`
}

type LabelSelector struct {
	MatchLabels      map[string]string          `json:"matchLabels,omitempty"`
	MatchExpressions []LabelSelectorRequirement `json:"matchExpressions,omitempty"`
}

type LabelSelectorRequirement struct {
	Key      string   `json:"key"`
	Operator string   `json:"operator"`
	Values   []string `json:"values,omitempty"`
}

type Variant struct {
	OS      string   `json:"os,omitempty"`
	Arch    string   `json:"arch,omitempty"`
	Command []string `json:"command,omitempty"`
	Args    []string `json:"args,omitempty"`
	Env     []EnvVar `json:"env,omitempty"`
}

type EnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value,omitempty"`
}

type WasmSpec struct {
	// URL of the module (http or https). Fetched once per machine and
	// cached by SHA256.
	URL string `json:"url,omitempty"`
	// ConfigMap with the module in binaryData, for small modules.
	ConfigMap *ConfigMapKey `json:"configMap,omitempty"`
	// SHA256 of the module, hex. Required with URL.
	SHA256 string   `json:"sha256,omitempty"`
	Args   []string `json:"args,omitempty"`
	Env    []EnvVar `json:"env,omitempty"`
}

type ConfigMapKey struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

type ProgramStatus struct {
	Runs               int32 `json:"runs,omitempty"`
	Running            int32 `json:"running,omitempty"`
	Finished           int32 `json:"finished,omitempty"`
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// Run is one instance of a Program on one Machine. Namespaced.
type Run struct {
	TypeMeta   `json:",inline"`
	ObjectMeta `json:"metadata,omitempty"`
	Spec       RunSpec   `json:"spec,omitempty"`
	Status     RunStatus `json:"status,omitempty"`
}

type RunSpec struct {
	Program     string `json:"program,omitempty"`
	MachineName string `json:"machineName,omitempty"`
	// OS of the machine the command below was resolved for.
	OS      string     `json:"os,omitempty"`
	Command []string   `json:"command,omitempty"`
	Args    []string   `json:"args,omitempty"`
	Env     []EnvVar   `json:"env,omitempty"`
	Wasm    *WasmSpec  `json:"wasm,omitempty"`
	App     *AppSpec   `json:"app,omitempty"`
	State   *StateSpec `json:"state,omitempty"`
	Image   string     `json:"image,omitempty"`
	// Platform is the build chosen for the machine and how it runs there:
	// "os/arch" plus ";native", ";isolation=<kind>" or ";wasm".
	Platform      string `json:"platform,omitempty"`
	RestartPolicy string `json:"restartPolicy,omitempty"`
	// ReplaceCmd makes Args replace the image's Cmd instead of following
	// it, as the args of a Kubernetes container do.
	ReplaceCmd bool `json:"replaceCmd,omitempty"`
	// Hostname of the instance where the isolation gives it one (a jail).
	Hostname string `json:"hostname,omitempty"`
	// Files are written into the instance's own copy of the image's
	// filesystem before it starts: the volumes of a Pod (configMap,
	// secret, downwardAPI, projected; emptyDir as a directory).
	Files []File `json:"files,omitempty"`
	// Sandbox groups the Runs that share one isolated instance (the
	// containers of a Pod share a zone); empty means a sandbox of its own.
	Sandbox string `json:"sandbox,omitempty"`
	// PodIP is the address of the sandbox where the isolation gives it its
	// own network stack, from the machine's podCIDR.
	PodIP string `json:"podIP,omitempty"`
	// Limits caps the sandbox (a zone's capped-cpu and capped-memory).
	Limits *Limits `json:"limits,omitempty"`
}

// Limits are the resource caps of a sandbox.
type Limits struct {
	// MilliCPU is the CPU cap in thousandths of a CPU; 0 is no cap.
	MilliCPU int64 `json:"milliCPU,omitempty"`
	// Memory is the memory cap in bytes; 0 is no cap.
	Memory int64 `json:"memory,omitempty"`
}

// File is a file or directory placed into an image's filesystem.
type File struct {
	// Path inside the image's filesystem, absolute, with forward slashes.
	Path string `json:"path"`
	// Data is the content (base64 in JSON).
	Data []byte `json:"data,omitempty"`
	// Mode is the permission bits; 0644 (files) or 0755 (directories)
	// when zero.
	Mode int32 `json:"mode,omitempty"`
	// Dir makes an empty directory instead of a file.
	Dir bool `json:"dir,omitempty"`
}

const (
	PhasePending   = "Pending"
	PhaseRunning   = "Running"
	PhaseSucceeded = "Succeeded"
	PhaseFailed    = "Failed"
	// PhaseReleased: the machine stopped the Run because it was moved away;
	// the last checkpoint is in status.
	PhaseReleased = "Released"
)

type RunStatus struct {
	Phase      string   `json:"phase,omitempty"`
	Machine    string   `json:"machine,omitempty"`
	OS         string   `json:"os,omitempty"`
	PID        int      `json:"pid,omitempty"`
	ExitCode   *int     `json:"exitCode,omitempty"`
	StartedAt  string   `json:"startedAt,omitempty"`
	FinishedAt string   `json:"finishedAt,omitempty"`
	Restarts   int32    `json:"restarts,omitempty"`
	Message    string   `json:"message,omitempty"`
	Output     []string `json:"output,omitempty"`
	// PodIP is the address the instance got where it has its own network
	// stack (a zone), empty where it shares the machine's.
	PodIP string `json:"podIP,omitempty"`
	// Sandbox names the isolated instance on the machine (a zone).
	Sandbox    string      `json:"sandbox,omitempty"`
	Checkpoint *Checkpoint `json:"checkpoint,omitempty"`
	// History lists the machines the Run has been on, oldest first.
	History []Placement `json:"history,omitempty"`
}

type Checkpoint struct {
	Adapter string `json:"adapter,omitempty"`
	// Data is the state, base64, at most 64 KiB; adapters with larger state
	// store it in object storage and put a reference here.
	Data     string `json:"data,omitempty"`
	Sequence int64  `json:"sequence,omitempty"`
	Machine  string `json:"machine,omitempty"`
	OS       string `json:"os,omitempty"`
	Time     string `json:"time,omitempty"`
}

type Placement struct {
	Machine string `json:"machine"`
	OS      string `json:"os,omitempty"`
	Since   string `json:"since,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

type RunList struct {
	TypeMeta `json:",inline"`
	Metadata struct {
		ResourceVersion string `json:"resourceVersion,omitempty"`
	} `json:"metadata,omitempty"`
	Items []Run `json:"items"`
}
