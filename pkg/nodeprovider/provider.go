// Package nodeprovider makes the machines of an uncontained core Nodes of
// the Kubernetes Pod API that a container module serves, in the manner of
// virtual-kubelet: it keeps a Node and its Lease for every eligible
// Machine, turns each container of a Pod bound to such a Node into a Run
// on that Machine, reports the Runs' state back as the Pod's status and
// serves the parts of the kubelet API that the module's kube-apiserver
// calls (container logs). The scheduler, the controller manager and
// kube-proxy of the module stay unchanged.
package nodeprovider

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/yamux"
	coordv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/utils/ptr"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
)

// Labels and annotations the provider sets.
const (
	LabelType           = "type"
	TypeUncontained     = "uncontained"
	LabelIsolation      = "uncontained.dev/isolation"
	AnnotationManaged   = "uncontained.dev/managed-by"
	ManagerName         = "unc-node-provider"
	AnnotationPod       = "uncontained.dev/pod"
	AnnotationContainer = "uncontained.dev/container"
)

var (
	machinesGVR = schema.GroupVersionResource{Group: api.Group, Version: api.Version, Resource: "machines"}
	runsGVR     = schema.GroupVersionResource{Group: api.Group, Version: api.Version, Resource: "runs"}
)

// Options configure a Provider.
type Options struct {
	// NodeIP is the address the module's kube-apiserver reaches this
	// provider's kubelet API on (the Nodes' InternalIP).
	NodeIP string
	// Port of the kubelet API (the Nodes' daemonEndpoints.kubeletEndpoint).
	Port int
	// MachineSelector picks the Machines that become Nodes; when nil,
	// every Machine whose OS is not linux and that runs images.
	MachineSelector labels.Selector
	// Capacity of each Node (the agents do not report it).
	CPU, Memory resource.Quantity
	MaxPods     int64
	// Version shows as the Nodes' kubelet version, "uncontained/<Version>".
	Version string
	// Interval between reconciliations; Node status and Leases are
	// renewed every LeaseInterval.
	Interval      time.Duration
	LeaseInterval time.Duration
	Logf          func(format string, args ...any)
}

// Provider is the node provider.
type Provider struct {
	kc  kubernetes.Interface
	dyn dynamic.Interface
	o   Options

	tun      tunnels
	certOnce sync.Once
	cert     tls.Certificate
	certErr  error

	mu        sync.Mutex
	machines  map[string]*api.Machine // node name -> machine, for eligible machines
	lastLease map[string]time.Time
	retryAt   map[string]time.Time // run name -> when to recreate a failed Run
	podIPs    map[string]string    // pod uid -> address from its machine's pod CIDR
}

// New makes a Provider.
func New(kc kubernetes.Interface, dyn dynamic.Interface, o Options) *Provider {
	if o.Interval == 0 {
		o.Interval = 2 * time.Second
	}
	if o.LeaseInterval == 0 {
		o.LeaseInterval = 10 * time.Second
	}
	if o.Port == 0 {
		o.Port = 10260
	}
	if o.MaxPods == 0 {
		o.MaxPods = 110
	}
	if o.CPU.IsZero() {
		o.CPU = resource.MustParse("4")
	}
	if o.Memory.IsZero() {
		o.Memory = resource.MustParse("8Gi")
	}
	if o.Logf == nil {
		o.Logf = log.Printf
	}
	return &Provider{kc: kc, dyn: dyn, o: o, machines: map[string]*api.Machine{}, tun: tunnels{sessions: map[string]*yamux.Session{}},
		lastLease: map[string]time.Time{}, retryAt: map[string]time.Time{}, podIPs: map[string]string{}}
}

// Run reconciles until ctx is done.
func (p *Provider) Run(ctx context.Context) error {
	t := time.NewTicker(p.o.Interval)
	defer t.Stop()
	for {
		if err := p.reconcileNodes(ctx); err != nil && ctx.Err() == nil {
			p.o.Logf("nodes: %v", err)
		}
		if err := p.reconcilePods(ctx); err != nil && ctx.Err() == nil {
			p.o.Logf("pods: %v", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

func fromUnstructured(u *unstructured.Unstructured, out any) error {
	b, err := u.MarshalJSON()
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func toUnstructured(v any) (*unstructured.Unstructured, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	u := &unstructured.Unstructured{}
	return u, u.UnmarshalJSON(b)
}

// containerCapability returns the "os/arch;isolation=<kind>" of a
// machine's image driver, or "" when it runs no images.
func containerCapability(m *api.Machine) string {
	for _, c := range m.Status.Capabilities {
		if v, ok := strings.CutPrefix(c, "container:"); ok && !strings.Contains(v, "isolation=vm") {
			return v
		}
	}
	return ""
}

func isolationOf(capability string) string {
	_, iso, _ := strings.Cut(capability, ";isolation=")
	return iso
}

func machineReady(m *api.Machine) (bool, string) {
	for _, c := range m.Status.Conditions {
		if c.Type == "Ready" {
			return c.Status == "True", c.Message
		}
	}
	return false, "no heartbeat yet"
}

func (p *Provider) eligible(m *api.Machine) bool {
	if containerCapability(m) == "" {
		return false
	}
	if p.o.MachineSelector != nil {
		return p.o.MachineSelector.Matches(labels.Set(m.Labels))
	}
	return m.Status.OS != "linux" && m.Status.OS != ""
}

// reconcileNodes keeps one Node per eligible Machine and removes the
// Nodes of Machines that are gone.
func (p *Provider) reconcileNodes(ctx context.Context) error {
	list, err := p.dyn.Resource(machinesGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	want := map[string]*api.Machine{}
	for i := range list.Items {
		m := &api.Machine{}
		if err := fromUnstructured(&list.Items[i], m); err != nil {
			continue
		}
		if p.eligible(m) {
			want[m.Name] = m
		}
	}
	p.mu.Lock()
	p.machines = want
	p.mu.Unlock()

	nodes, err := p.kc.CoreV1().Nodes().List(ctx, metav1.ListOptions{LabelSelector: LabelType + "=" + TypeUncontained})
	if err != nil {
		return err
	}
	have := map[string]*corev1.Node{}
	for i := range nodes.Items {
		n := &nodes.Items[i]
		if n.Annotations[AnnotationManaged] != ManagerName {
			continue
		}
		have[n.Name] = n
		if _, ok := want[n.Name]; !ok {
			p.o.Logf("machine %s is gone: deleting its node", n.Name)
			if err := p.kc.CoreV1().Nodes().Delete(ctx, n.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				p.o.Logf("delete node %s: %v", n.Name, err)
			}
			_ = p.kc.CoordinationV1().Leases(corev1.NamespaceNodeLease).Delete(ctx, n.Name, metav1.DeleteOptions{})
		}
	}
	for name, m := range want {
		n := have[name]
		if n == nil {
			n, err = p.kc.CoreV1().Nodes().Create(ctx, p.newNode(m), metav1.CreateOptions{})
			if err != nil {
				p.o.Logf("create node %s: %v", name, err)
				continue
			}
			p.o.Logf("node %s created for machine %s (%s)", name, m.Name, containerCapability(m))
		}
		if err := p.syncNode(ctx, n, m); err != nil {
			p.o.Logf("node %s: %v", name, err)
		}
	}
	return nil
}

func (p *Provider) nodeLabels(m *api.Machine) map[string]string {
	cap := containerCapability(m)
	plat, _, _ := strings.Cut(cap, ";")
	osName, arch, _ := strings.Cut(plat, "/")
	return map[string]string{
		corev1.LabelOSStable:   osName,
		corev1.LabelArchStable: arch,
		corev1.LabelHostname:   m.Name,
		LabelType:              TypeUncontained,
		LabelIsolation:         isolationOf(cap),
	}
}

func (p *Provider) newNode(m *api.Machine) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:        m.Name,
			Labels:      p.nodeLabels(m),
			Annotations: map[string]string{AnnotationManaged: ManagerName},
		},
		Spec: corev1.NodeSpec{ProviderID: "uncontained://" + m.Name},
	}
}

// syncNode renews the Node's status and Lease every LeaseInterval, or at
// once when the machine's readiness changed.
func (p *Provider) syncNode(ctx context.Context, n *corev1.Node, m *api.Machine) error {
	ready, msg := machineReady(m)
	cur := corev1.ConditionUnknown
	var prev *corev1.NodeCondition
	for i := range n.Status.Conditions {
		if n.Status.Conditions[i].Type == corev1.NodeReady {
			prev = &n.Status.Conditions[i]
			cur = prev.Status
		}
	}
	want := corev1.ConditionFalse
	if ready {
		want = corev1.ConditionTrue
	}
	p.mu.Lock()
	due := time.Since(p.lastLease[n.Name]) >= p.o.LeaseInterval
	p.mu.Unlock()
	labelsChanged := false
	for k, v := range p.nodeLabels(m) {
		if n.Labels[k] != v {
			labelsChanged = true
		}
	}
	if !due && cur == want && !labelsChanged {
		return nil
	}
	if labelsChanged {
		patch, _ := json.Marshal(map[string]any{"metadata": map[string]any{"labels": p.nodeLabels(m)}})
		var err error
		if n, err = p.kc.CoreV1().Nodes().Patch(ctx, n.Name, "application/merge-patch+json", patch, metav1.PatchOptions{}); err != nil {
			return err
		}
	}
	now := metav1.Now()
	transition := now
	if prev != nil && prev.Status == want {
		transition = prev.LastTransitionTime
	}
	reason, message := "KubeletReady", "uncontained agent is posting ready status: "+msg
	if !ready {
		reason, message = "KubeletNotReady", "machine is not ready: "+msg
	}
	cond := func(t corev1.NodeConditionType, st corev1.ConditionStatus, reason, message string) corev1.NodeCondition {
		tt := now
		for _, c := range n.Status.Conditions {
			if c.Type == t && c.Status == st {
				tt = c.LastTransitionTime
			}
		}
		return corev1.NodeCondition{Type: t, Status: st, Reason: reason, Message: message, LastHeartbeatTime: now, LastTransitionTime: tt}
	}
	capacity := corev1.ResourceList{
		corev1.ResourceCPU:    p.o.CPU,
		corev1.ResourceMemory: p.o.Memory,
		corev1.ResourcePods:   *resource.NewQuantity(p.o.MaxPods, resource.DecimalSI),
	}
	n.Status.Capacity, n.Status.Allocatable = capacity, capacity
	n.Status.Conditions = []corev1.NodeCondition{
		{Type: corev1.NodeReady, Status: want, Reason: reason, Message: message, LastHeartbeatTime: now, LastTransitionTime: transition},
		cond(corev1.NodeMemoryPressure, corev1.ConditionFalse, "KubeletHasSufficientMemory", "no memory pressure reported"),
		cond(corev1.NodeDiskPressure, corev1.ConditionFalse, "KubeletHasNoDiskPressure", "no disk pressure reported"),
		cond(corev1.NodePIDPressure, corev1.ConditionFalse, "KubeletHasSufficientPID", "no PID pressure reported"),
	}
	n.Status.Addresses = []corev1.NodeAddress{
		{Type: corev1.NodeInternalIP, Address: p.o.NodeIP},
		{Type: corev1.NodeHostName, Address: m.Name},
	}
	n.Status.DaemonEndpoints = corev1.NodeDaemonEndpoints{KubeletEndpoint: corev1.DaemonEndpoint{Port: int32(p.o.Port)}}
	cap := containerCapability(m)
	n.Status.NodeInfo = corev1.NodeSystemInfo{
		MachineID:               m.UID,
		SystemUUID:              m.UID,
		BootID:                  m.UID,
		KernelVersion:           m.Status.OSVersion,
		OSImage:                 m.Status.OSVersion,
		ContainerRuntimeVersion: "uncontained://" + isolationOf(cap),
		KubeletVersion:          "uncontained/" + m.Status.AgentVersion,
		KubeProxyVersion:        "",
		OperatingSystem:         m.Status.OS,
		Architecture:            m.Status.Arch,
	}
	if _, err := p.kc.CoreV1().Nodes().UpdateStatus(ctx, n, metav1.UpdateOptions{}); err != nil {
		return err
	}
	if err := p.renewLease(ctx, n); err != nil {
		return fmt.Errorf("lease: %w", err)
	}
	p.mu.Lock()
	p.lastLease[n.Name] = time.Now()
	p.mu.Unlock()
	return nil
}

// renewLease keeps the Node's Lease in kube-node-lease fresh, which the
// node lifecycle controller of the module reads as the kubelet's
// heartbeat.
func (p *Provider) renewLease(ctx context.Context, n *corev1.Node) error {
	leases := p.kc.CoordinationV1().Leases(corev1.NamespaceNodeLease)
	now := metav1.NewMicroTime(time.Now())
	l, err := leases.Get(ctx, n.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = leases.Create(ctx, &coordv1.Lease{
			ObjectMeta: metav1.ObjectMeta{Name: n.Name, Namespace: corev1.NamespaceNodeLease,
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "v1", Kind: "Node", Name: n.Name, UID: n.UID}}},
			Spec: coordv1.LeaseSpec{HolderIdentity: ptr.To(n.Name), LeaseDurationSeconds: ptr.To(int32(40)), RenewTime: &now},
		}, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	l.Spec.HolderIdentity, l.Spec.LeaseDurationSeconds, l.Spec.RenewTime = ptr.To(n.Name), ptr.To(int32(40)), &now
	_, err = leases.Update(ctx, l, metav1.UpdateOptions{})
	return err
}

// machine returns the eligible machine behind a node name.
func (p *Provider) machine(node string) *api.Machine {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.machines[node]
}
