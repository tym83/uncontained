package controller

import (
	"testing"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
)

func machine(name, os string, ready bool, caps ...string) *api.Machine {
	st := "False"
	if ready {
		st = "True"
	}
	m := &api.Machine{}
	m.Name = name
	m.Labels = map[string]string{api.LabelOS: os}
	m.Status.OS, m.Status.Arch, m.Status.Capabilities = os, "amd64", caps
	m.Status.Conditions = []api.Condition{{Type: "Ready", Status: st}}
	return m
}

func TestVariantFallback(t *testing.T) {
	p := &api.Program{Spec: api.ProgramSpec{Variants: []api.Variant{
		{OS: "windows", Command: []string{"cmd"}},
		{Command: []string{"sh"}},
	}}}
	if v := variantFor(p, "windows", "amd64"); v.Command[0] != "cmd" {
		t.Fatal("windows variant not chosen")
	}
	if v := variantFor(p, "freebsd", "amd64"); v.Command[0] != "sh" {
		t.Fatal("default variant not chosen")
	}
}

func TestPickSkipsNotReadyAndSpreads(t *testing.T) {
	p := &api.Program{Spec: api.ProgramSpec{Wasm: &api.WasmSpec{URL: "x"}}}
	ms := []*api.Machine{
		machine("a-mac", "darwin", false, "wasm"),
		machine("b-bsd", "freebsd", true, "wasm"),
		machine("c-lin", "linux", true, "exec"),
		machine("d-p9", "plan9", true, "wasm"),
	}
	got := pick(p, ms, map[string]int{"b-bsd": 1}, map[string]int{}, "")
	if got == nil || got.Name != "d-p9" {
		t.Fatalf("picked %v", got)
	}
}

func TestHasApp(t *testing.T) {
	m := machine("m", "darwin", true, "app:google-chrome@143")
	if !hasApp(m, &api.AppSpec{Name: "google-chrome", MinMajor: 120}) || hasApp(m, &api.AppSpec{Name: "google-chrome", MinMajor: 150}) {
		t.Fatal("app version matching is wrong")
	}
}
