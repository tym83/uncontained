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
	if !hasApp(machine("p", "android", true, "app:google-chrome@131;restore-only"), &api.AppSpec{Name: "google-chrome", MinMajor: 120}) {
		t.Fatal("a restore-only Chrome is still a target")
	}
	m := machine("m", "darwin", true, "app:google-chrome@143")
	if !hasApp(m, &api.AppSpec{Name: "google-chrome", MinMajor: 120}) || hasApp(m, &api.AppSpec{Name: "google-chrome", MinMajor: 150}) {
		t.Fatal("app version matching is wrong")
	}
}

func TestPlatformsPreferNative(t *testing.T) {
	p := &api.Program{Spec: api.ProgramSpec{
		Platforms: []string{"linux/amd64", "freebsd/amd64", "wasip1/wasm"},
		Variants:  []api.Variant{{Command: []string{"./primes"}}},
		Wasm:      &api.WasmSpec{URL: "x", SHA256: "y"},
	}}
	ms := []*api.Machine{
		machine("a-p9", "plan9", true, "wasm", "exec"),
		machine("b-bsd", "freebsd", true, "wasm", "exec"),
		machine("c-mac", "darwin", true, "exec"),
	}
	if got := pick(p, ms, map[string]int{}, map[string]int{}, ""); got == nil || got.Name != "b-bsd" {
		t.Fatalf("picked %v, want the native freebsd build", got)
	}
	if eligible(p, ms[2]) {
		t.Fatal("darwin has neither a build nor wasm")
	}
	r := &api.Run{}
	resolve(p, r, ms[0])
	if r.Spec.Platform != "wasip1/wasm;wasm" || r.Spec.Wasm == nil || r.Spec.Command != nil {
		t.Fatalf("plan9 run: %+v", r.Spec)
	}
	resolve(p, r, ms[1])
	if r.Spec.Platform != "freebsd/amd64;native" || r.Spec.Wasm != nil || r.Spec.Command[0] != "./primes" {
		t.Fatalf("freebsd run: %+v", r.Spec)
	}
}

func TestPlatformsContainerIsolation(t *testing.T) {
	p := &api.Program{Spec: api.ProgramSpec{Image: "ghcr.io/x/y:1", Platforms: []string{"linux/amd64", "linux/arm64"}}}
	vm := machine("a-mac", "darwin", true, "container:linux/arm64;isolation=vm")
	jail := machine("b-bsd", "freebsd", true, "container:linux/amd64;isolation=jail")
	lin := machine("c-lin", "linux", true, "container:linux/amd64;isolation=namespaces")
	none := machine("d-win", "windows", true, "container:windows/amd64;isolation=process")
	if eligible(p, none) {
		t.Fatal("windows container driver cannot run a linux image")
	}
	if got := pick(p, []*api.Machine{vm, jail, lin}, map[string]int{}, map[string]int{}, ""); got.Name != "b-bsd" && got.Name != "c-lin" {
		t.Fatalf("picked %s, want a sandbox before a VM", got.Name)
	}
	if got := pick(p, []*api.Machine{vm, jail}, map[string]int{}, map[string]int{}, ""); got.Name != "b-bsd" {
		t.Fatalf("picked %s", got.Name)
	}
	r := &api.Run{}
	resolve(p, r, vm)
	if r.Spec.Platform != "linux/arm64;isolation=vm" || r.Spec.Image == "" {
		t.Fatalf("vm run: %+v", r.Spec)
	}
}

func TestImageWasmVariant(t *testing.T) {
	p := &api.Program{Spec: api.ProgramSpec{
		Image:     "ghcr.io/x/y:1",
		Platforms: []string{"linux/amd64", "wasip1/wasm"},
		Variants:  []api.Variant{{OS: "wasip1", Args: []string{"-once"}}, {Args: []string{"-listen", ":9000"}}},
	}}
	nb := machine("a-nb", "netbsd", true, "wasm", "container:netbsd/amd64;isolation=process")
	p9 := machine("b-p9", "plan9", true, "wasm", "exec")
	lin := machine("c-lin", "linux", true, "wasm", "container:linux/amd64;isolation=chroot")
	if !eligible(p, nb) {
		t.Fatal("netbsd runs the wasm variant with its image driver")
	}
	if eligible(p, p9) {
		t.Fatal("a machine without the image driver cannot run an image's wasm variant")
	}
	r := &api.Run{}
	resolve(p, r, nb)
	if r.Spec.Platform != "wasip1/wasm;wasm" || r.Spec.Image == "" || len(r.Spec.Args) != 1 || r.Spec.Args[0] != "-once" {
		t.Fatalf("netbsd run: %+v", r.Spec)
	}
	resolve(p, r, lin)
	if r.Spec.Platform != "linux/amd64;isolation=chroot" || r.Spec.Args[0] != "-listen" {
		t.Fatalf("linux run: %+v", r.Spec)
	}
}
