package nodeprovider

import (
	"reflect"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
)

func TestExpand(t *testing.T) {
	vars := map[string]string{"A": "1", "B": "two"}
	for in, want := range map[string]string{
		"$(A)-$(B)": "1-two",
		"$(C)":      "$(C)",
		"$$(A)":     "$(A)",
		"x$":        "x$",
		"$(A":       "$(A",
	} {
		if got := Expand(in, vars); got != want {
			t.Errorf("Expand(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNewLines(t *testing.T) {
	cases := []struct{ prev, cur, want []string }{
		{nil, []string{"a"}, []string{"a"}},
		{[]string{"a", "b"}, []string{"a", "b", "c"}, []string{"c"}},
		{[]string{"a", "b", "c"}, []string{"b", "c", "d", "e"}, []string{"d", "e"}},
		{[]string{"a"}, []string{"a"}, nil},
	}
	for _, c := range cases {
		if got := NewLines(c.prev, c.cur); len(got)+len(c.want) > 0 && !reflect.DeepEqual(got, c.want) {
			t.Errorf("NewLines(%v, %v) = %v, want %v", c.prev, c.cur, got, c.want)
		}
	}
}

func TestRunName(t *testing.T) {
	if RunName("p", "c") != "p-c" {
		t.Fatal(RunName("p", "c"))
	}
	if n := RunName(strings.Repeat("x", 250), "c"); len(n) > 253 {
		t.Fatalf("too long: %d", len(n))
	}
}

func TestPodStatus(t *testing.T) {
	m := &api.Machine{}
	m.Status.Addresses = []string{"10.0.0.9"}
	pod := &corev1.Pod{Spec: corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever,
		Containers: []corev1.Container{{Name: "a"}, {Name: "b"}}}}
	zero, one := 0, 1
	run := func(phase string, code *int) *api.Run {
		r := &api.Run{}
		r.Status.Phase, r.Status.ExitCode = phase, code
		r.Status.StartedAt, r.Status.FinishedAt = "2026-12-04T10:00:00Z", "2026-12-04T10:00:05Z"
		return r
	}
	now := time.Now()
	st := podStatus(pod, m, "", map[string]*api.Run{"a": run(api.PhaseRunning, nil)}, nil, now)
	if st.Phase != corev1.PodRunning || st.PodIP != "10.0.0.9" {
		t.Fatalf("running: %s %s", st.Phase, st.PodIP)
	}
	st = podStatus(pod, m, "", map[string]*api.Run{"a": run(api.PhaseSucceeded, &zero), "b": run(api.PhaseSucceeded, &zero)}, nil, now)
	if st.Phase != corev1.PodSucceeded {
		t.Fatalf("succeeded: %s", st.Phase)
	}
	st = podStatus(pod, m, "", map[string]*api.Run{"a": run(api.PhaseSucceeded, &zero), "b": run(api.PhaseFailed, &one)}, nil, now)
	if st.Phase != corev1.PodFailed || st.ContainerStatuses[1].State.Terminated.ExitCode != 1 {
		t.Fatalf("failed: %s", st.Phase)
	}
	st = podStatus(pod, m, "", nil, map[string]string{"a": "no configmap"}, now)
	if st.Phase != corev1.PodPending || st.ContainerStatuses[0].State.Waiting.Reason != "CreateContainerConfigError" {
		t.Fatalf("config error: %s", st.Phase)
	}
}

func TestPodAddress(t *testing.T) {
	p := New(nil, nil, Options{})
	m := &api.Machine{}
	m.Status.Addresses = []string{"10.0.0.9"}
	pod := func(uid string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: types.UID(uid)}}
	}
	if ip := p.podAddress(pod("a"), m, nil); ip != "10.0.0.9" {
		t.Fatalf("without a pod CIDR: %s", ip)
	}
	m.Status.PodCIDR = "10.250.0.0/24"
	used := map[string]bool{"10.250.0.2": true}
	if ip := p.podAddress(pod("a"), m, used); ip != "10.250.0.3" {
		t.Fatalf("first free: %s", ip)
	}
	if ip := p.podAddress(pod("b"), m, used); ip != "10.250.0.4" {
		t.Fatalf("next: %s", ip)
	}
	if ip := p.podAddress(pod("a"), m, map[string]bool{}); ip != "10.250.0.3" {
		t.Fatalf("stable: %s", ip)
	}
}

func TestPodLimits(t *testing.T) {
	c := func(cpu, mem string) corev1.Container {
		l := corev1.ResourceList{}
		if cpu != "" {
			l[corev1.ResourceCPU] = resource.MustParse(cpu)
		}
		if mem != "" {
			l[corev1.ResourceMemory] = resource.MustParse(mem)
		}
		return corev1.Container{Resources: corev1.ResourceRequirements{Limits: l}}
	}
	pod := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{c("500m", "256Mi"), c("250m", "")}}}
	l := podLimits(pod)
	if l == nil || l.MilliCPU != 750 || l.Memory != 0 {
		t.Fatalf("limits: %+v", l)
	}
	pod.Spec.Containers = []corev1.Container{c("", "")}
	if podLimits(pod) != nil {
		t.Fatal("no limits expected")
	}
}
