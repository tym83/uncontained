package nodeprovider

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
)

// RunName is the name of the Run of a Pod's container: "<pod>-<container>",
// hashed when that is longer than an object name may be.
func RunName(pod, container string) string {
	n := pod + "-" + container
	if len(n) <= 253 {
		return n
	}
	h := sha256.Sum256([]byte(n))
	return n[:240] + "-" + hex.EncodeToString(h[:6])
}

// reconcilePods acts as the kubelet for the Pods bound to the provider's
// Nodes.
func (p *Provider) reconcilePods(ctx context.Context) error {
	p.mu.Lock()
	nodes := len(p.machines)
	p.mu.Unlock()
	pods, err := p.kc.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	runList, err := p.dyn.Resource(runsGVR).Namespace("").List(ctx, metav1.ListOptions{LabelSelector: api.LabelPodUID})
	if err != nil {
		return err
	}
	runs := map[string]*api.Run{} // namespace/name
	byPod := map[string]int{}     // pod uid -> runs
	for i := range runList.Items {
		r := &api.Run{}
		if err := fromUnstructured(&runList.Items[i], r); err != nil {
			continue
		}
		runs[r.Namespace+"/"+r.Name] = r
		byPod[r.Labels[api.LabelPodUID]]++
	}
	live := map[string]bool{}
	// Addresses in use per node: of the Pods that are not finished.
	used := map[string]map[string]bool{}
	p.mu.Lock()
	for i := range pods.Items {
		pod := &pods.Items[i]
		if pod.Spec.NodeName == "" || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		if used[pod.Spec.NodeName] == nil {
			used[pod.Spec.NodeName] = map[string]bool{}
		}
		if ip := p.podIPs[string(pod.UID)]; ip != "" {
			used[pod.Spec.NodeName][ip] = true
		} else if pod.Status.PodIP != "" {
			used[pod.Spec.NodeName][pod.Status.PodIP] = true
		}
	}
	p.mu.Unlock()
	for i := range pods.Items {
		pod := &pods.Items[i]
		live[string(pod.UID)] = true
		if pod.Spec.NodeName == "" {
			continue
		}
		m := p.machine(pod.Spec.NodeName)
		if m == nil {
			continue
		}
		ip := p.podAddress(pod, m, used[pod.Spec.NodeName])
		if err := p.syncPod(ctx, pod, m, ip, runs, byPod[string(pod.UID)]); err != nil && ctx.Err() == nil {
			p.o.Logf("pod %s/%s: %v", pod.Namespace, pod.Name, err)
		}
	}
	p.mu.Lock()
	for uid := range p.podIPs {
		if !live[uid] {
			delete(p.podIPs, uid)
		}
	}
	p.mu.Unlock()
	// Runs of Pods that are gone (the garbage collector of the core also
	// removes them through their owner reference).
	for _, r := range runs {
		if !live[r.Labels[api.LabelPodUID]] && r.DeletionTimestamp == "" && nodes > 0 {
			_ = p.deleteRun(ctx, r)
		}
	}
	return nil
}

func (p *Provider) deleteRun(ctx context.Context, r *api.Run) error {
	err := p.dyn.Resource(runsGVR).Namespace(r.Namespace).Delete(ctx, r.Name, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func (p *Provider) syncPod(ctx context.Context, pod *corev1.Pod, m *api.Machine, ip string, runs map[string]*api.Run, nRuns int) error {
	if pod.DeletionTimestamp != nil {
		// The kubelet's part of a deletion: stop the containers (delete
		// their Runs; the agent stops the processes), then remove the Pod.
		left := 0
		for _, c := range pod.Spec.Containers {
			if r := runs[pod.Namespace+"/"+RunName(pod.Name, c.Name)]; r != nil && r.Labels[api.LabelPodUID] == string(pod.UID) {
				left++
				if r.DeletionTimestamp == "" {
					if err := p.deleteRun(ctx, r); err != nil {
						return err
					}
				}
			}
		}
		if left > 0 || nRuns > 0 {
			return nil
		}
		err := p.kc.CoreV1().Pods(pod.Namespace).Delete(ctx, pod.Name, metav1.DeleteOptions{
			GracePeriodSeconds: ptr.To(int64(0)), Preconditions: &metav1.Preconditions{UID: &pod.UID}})
		if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
			return nil
		}
		if err == nil {
			p.o.Logf("pod %s/%s deleted", pod.Namespace, pod.Name)
		}
		return err
	}

	terminal := pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
	byContainer := map[string]*api.Run{}
	configErr := map[string]string{}
	for _, c := range pod.Spec.Containers {
		name := RunName(pod.Name, c.Name)
		r := runs[pod.Namespace+"/"+name]
		if r != nil && r.Labels[api.LabelPodUID] != string(pod.UID) {
			// A Run of an earlier Pod with the same name.
			_ = p.deleteRun(ctx, r)
			continue
		}
		if r != nil && r.DeletionTimestamp == "" && p.shouldRetry(pod, r) {
			p.o.Logf("run %s/%s failed to start (%s): starting it again", r.Namespace, r.Name, r.Status.Message)
			_ = p.deleteRun(ctx, r)
			r = nil
		}
		if r == nil && !terminal {
			p.mu.Lock()
			wait := time.Now().Before(p.retryAt[pod.Namespace+"/"+name])
			p.mu.Unlock()
			if wait {
				continue
			}
			spec, err := p.runSpec(ctx, pod, &c, m, ip)
			if err != nil {
				configErr[c.Name] = err.Error()
				p.mu.Lock()
				p.retryAt[pod.Namespace+"/"+name] = time.Now().Add(5 * time.Second)
				p.mu.Unlock()
				continue
			}
			r, err = p.createRun(ctx, pod, &c, m, name, spec)
			if err != nil {
				configErr[c.Name] = err.Error()
				continue
			}
			p.o.Logf("pod %s/%s: run %s created on %s (%s)", pod.Namespace, pod.Name, name, m.Name, spec.Platform)
		}
		byContainer[c.Name] = r
	}
	st := podStatus(pod, m, ip, byContainer, configErr, time.Now())
	if apiequality.Semantic.DeepEqual(st, pod.Status) {
		return nil
	}
	pod.Status = st
	_, err := p.kc.CoreV1().Pods(pod.Namespace).UpdateStatus(ctx, pod, metav1.UpdateOptions{})
	if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// shouldRetry: a Run that could not start (no exit code) is started again
// after a pause unless the Pod's restart policy is Never. Processes that
// exit are restarted by the agent itself.
func (p *Provider) shouldRetry(pod *corev1.Pod, r *api.Run) bool {
	if pod.Spec.RestartPolicy == corev1.RestartPolicyNever || r.Status.Phase != api.PhaseFailed || r.Status.ExitCode != nil {
		return false
	}
	t, err := time.Parse(time.RFC3339, r.Status.FinishedAt)
	return err == nil && time.Since(t) > 10*time.Second
}

func (p *Provider) createRun(ctx context.Context, pod *corev1.Pod, c *corev1.Container, m *api.Machine, name string, spec api.RunSpec) (*api.Run, error) {
	f := false
	r := &api.Run{
		TypeMeta: api.TypeMeta{APIVersion: api.APIVersion, Kind: "Run"},
		ObjectMeta: api.ObjectMeta{
			Name:      name,
			Namespace: pod.Namespace,
			Labels:    map[string]string{api.LabelMachine: m.Name, api.LabelPodUID: string(pod.UID)},
			Annotations: map[string]string{
				AnnotationPod: pod.Namespace + "/" + pod.Name, AnnotationContainer: c.Name, AnnotationManaged: ManagerName,
			},
			OwnerReferences: []api.OwnerReference{{APIVersion: "v1", Kind: "Pod", Name: pod.Name, UID: string(pod.UID), BlockOwnerDeletion: &f}},
		},
		Spec: spec,
	}
	u, err := toUnstructured(r)
	if err != nil {
		return nil, err
	}
	out, err := p.dyn.Resource(runsGVR).Namespace(pod.Namespace).Create(ctx, u, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return nil, fmt.Errorf("run %s exists already", name)
	}
	if err != nil {
		return nil, err
	}
	created := &api.Run{}
	return created, fromUnstructured(out, created)
}

// PodIP is the address a Pod on a machine has: the machine's own, since
// the processes share its network stack.
func PodIP(m *api.Machine) string {
	if len(m.Status.Addresses) > 0 {
		return m.Status.Addresses[0]
	}
	return ""
}

// podAddress is the address of a Pod on machine m: one of its own from
// the machine's pod CIDR where the machine gives each Pod a network stack
// (an illumos zone with exclusive IP), else the machine's address. An
// address once given stays with the Pod; used lists the node's addresses
// taken by other Pods.
func (p *Provider) podAddress(pod *corev1.Pod, m *api.Machine, used map[string]bool) string {
	_, cidr, err := net.ParseCIDR(m.Status.PodCIDR)
	if err != nil || cidr.IP.To4() == nil {
		return PodIP(m)
	}
	uid := string(pod.UID)
	p.mu.Lock()
	defer p.mu.Unlock()
	if ip := p.podIPs[uid]; ip != "" {
		return ip
	}
	if ip := net.ParseIP(pod.Status.PodIP); ip != nil && cidr.Contains(ip) {
		p.podIPs[uid] = ip.String()
		return ip.String()
	}
	ones, bits := cidr.Mask.Size()
	base := binary.BigEndian.Uint32(cidr.IP.To4())
	// .0 is the network, .1 the machine's own address on the pod network.
	for i := uint32(2); i+1 < uint32(1)<<uint(bits-ones); i++ {
		b := make(net.IP, 4)
		binary.BigEndian.PutUint32(b, base+i)
		if ip := b.String(); !used[ip] {
			if used != nil {
				used[ip] = true
			}
			p.podIPs[uid] = ip
			return ip
		}
	}
	return PodIP(m)
}

// podLimits is the sum of the containers' CPU and memory limits, the cap
// of a sandbox the containers share; a resource some container does not
// limit is not capped.
func podLimits(pod *corev1.Pod) *api.Limits {
	var l api.Limits
	cpuOK, memOK := true, true
	for _, c := range pod.Spec.Containers {
		if q, ok := c.Resources.Limits[corev1.ResourceCPU]; ok {
			l.MilliCPU += q.MilliValue()
		} else {
			cpuOK = false
		}
		if q, ok := c.Resources.Limits[corev1.ResourceMemory]; ok {
			l.Memory += q.Value()
		} else {
			memOK = false
		}
	}
	if !cpuOK {
		l.MilliCPU = 0
	}
	if !memOK {
		l.Memory = 0
	}
	if l.MilliCPU == 0 && l.Memory == 0 {
		return nil
	}
	return &l
}

// podStatus derives a Pod's status from the Runs of its containers; ip is
// the Pod's address (a Run that reports the address of its sandbox wins).
func podStatus(pod *corev1.Pod, m *api.Machine, ip string, runs map[string]*api.Run, configErr map[string]string, now time.Time) corev1.PodStatus {
	st := *pod.Status.DeepCopy()
	for _, r := range runs {
		if r != nil && r.Status.PodIP != "" {
			ip = r.Status.PodIP
		}
	}
	if ip == "" {
		ip = PodIP(m)
	}
	if ip != "" {
		st.PodIP, st.PodIPs = ip, []corev1.PodIP{{IP: ip}}
	}
	if h := PodIP(m); h != "" {
		st.HostIP, st.HostIPs = h, []corev1.HostIP{{IP: h}}
	}
	if st.StartTime == nil {
		st.StartTime = ptr.To(metav1.NewTime(now))
	}
	terminal := st.Phase == corev1.PodSucceeded || st.Phase == corev1.PodFailed
	var statuses []corev1.ContainerStatus
	running, succeeded, failed, waiting := 0, 0, 0, 0
	for _, c := range pod.Spec.Containers {
		cs := corev1.ContainerStatus{Name: c.Name, Image: c.Image, ImageID: c.Image}
		for _, old := range pod.Status.ContainerStatuses {
			if old.Name == c.Name {
				cs.LastTerminationState = old.LastTerminationState
			}
		}
		r := runs[c.Name]
		switch {
		case r == nil && configErr[c.Name] != "":
			cs.State.Waiting = &corev1.ContainerStateWaiting{Reason: "CreateContainerConfigError", Message: configErr[c.Name]}
			waiting++
		case r == nil:
			cs.State.Waiting = &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}
			waiting++
		default:
			cs.ContainerID = "uncontained://" + r.UID
			cs.RestartCount = r.Status.Restarts
			started := parseTime(r.Status.StartedAt)
			switch r.Status.Phase {
			case api.PhaseRunning:
				cs.State.Running = &corev1.ContainerStateRunning{StartedAt: started}
				cs.Ready, cs.Started = true, ptr.To(true)
				running++
			case api.PhaseSucceeded, api.PhaseFailed:
				t := &corev1.ContainerStateTerminated{StartedAt: started, FinishedAt: parseTime(r.Status.FinishedAt), Message: r.Status.Message}
				switch {
				case r.Status.ExitCode == nil:
					t.ExitCode, t.Reason = 128, "StartError"
				case *r.Status.ExitCode == 0:
					t.Reason = "Completed"
				default:
					t.ExitCode, t.Reason = int32(*r.Status.ExitCode), "Error"
				}
				cs.State.Terminated = t
				cs.Started = ptr.To(false)
				if t.ExitCode == 0 {
					succeeded++
				} else {
					failed++
				}
			default:
				cs.State.Waiting = &corev1.ContainerStateWaiting{Reason: "ContainerCreating", Message: r.Status.Message}
				waiting++
			}
		}
		statuses = append(statuses, cs)
	}
	n := len(pod.Spec.Containers)
	if !terminal {
		switch {
		case succeeded == n:
			st.Phase = corev1.PodSucceeded
		case succeeded+failed == n && pod.Spec.RestartPolicy != corev1.RestartPolicyAlways:
			st.Phase = corev1.PodFailed
		case running > 0 || succeeded+failed > 0:
			st.Phase = corev1.PodRunning
		default:
			st.Phase = corev1.PodPending
		}
		st.ContainerStatuses = statuses
	}
	allReady := running == n && st.Phase == corev1.PodRunning
	ready := corev1.ConditionFalse
	if allReady {
		ready = corev1.ConditionTrue
	}
	reason := ""
	switch {
	case st.Phase == corev1.PodSucceeded || st.Phase == corev1.PodFailed:
		reason = "PodCompleted"
	case !allReady:
		reason = "ContainersNotReady"
	}
	setCond := func(t corev1.PodConditionType, s corev1.ConditionStatus, reason string) {
		for i := range st.Conditions {
			if st.Conditions[i].Type == t {
				if st.Conditions[i].Status != s {
					st.Conditions[i].LastTransitionTime = metav1.NewTime(now)
				}
				st.Conditions[i].Status, st.Conditions[i].Reason = s, reason
				return
			}
		}
		st.Conditions = append(st.Conditions, corev1.PodCondition{Type: t, Status: s, Reason: reason, LastTransitionTime: metav1.NewTime(now)})
	}
	setCond(corev1.PodReadyToStartContainers, corev1.ConditionTrue, "")
	setCond(corev1.PodInitialized, corev1.ConditionTrue, "")
	setCond(corev1.ContainersReady, ready, reason)
	setCond(corev1.PodReady, ready, reason)
	setCond(corev1.PodScheduled, corev1.ConditionTrue, "")
	_ = waiting
	return st
}

func parseTime(s string) metav1.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return metav1.Time{}
	}
	return metav1.NewTime(t)
}
