package nodeprovider

import (
	"reflect"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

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
	st := podStatus(pod, m, map[string]*api.Run{"a": run(api.PhaseRunning, nil)}, nil, now)
	if st.Phase != corev1.PodRunning || st.PodIP != "10.0.0.9" {
		t.Fatalf("running: %s %s", st.Phase, st.PodIP)
	}
	st = podStatus(pod, m, map[string]*api.Run{"a": run(api.PhaseSucceeded, &zero), "b": run(api.PhaseSucceeded, &zero)}, nil, now)
	if st.Phase != corev1.PodSucceeded {
		t.Fatalf("succeeded: %s", st.Phase)
	}
	st = podStatus(pod, m, map[string]*api.Run{"a": run(api.PhaseSucceeded, &zero), "b": run(api.PhaseFailed, &one)}, nil, now)
	if st.Phase != corev1.PodFailed || st.ContainerStatuses[1].State.Terminated.ExitCode != 1 {
		t.Fatalf("failed: %s", st.Phase)
	}
	st = podStatus(pod, m, nil, map[string]string{"a": "no configmap"}, now)
	if st.Phase != corev1.PodPending || st.ContainerStatuses[0].State.Waiting.Reason != "CreateContainerConfigError" {
		t.Fatalf("config error: %s", st.Phase)
	}
}
