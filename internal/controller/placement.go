package controller

import (
	"sort"
	"strconv"
	"strings"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
)

// matches reports whether labels satisfy a selector; a nil selector
// matches everything.
func matches(sel *api.LabelSelector, labels map[string]string) bool {
	if sel == nil {
		return true
	}
	for k, v := range sel.MatchLabels {
		if labels[k] != v {
			return false
		}
	}
	for _, e := range sel.MatchExpressions {
		v, ok := labels[e.Key]
		in := false
		for _, x := range e.Values {
			if x == v {
				in = true
			}
		}
		switch e.Operator {
		case "In":
			if !ok || !in {
				return false
			}
		case "NotIn":
			if ok && in {
				return false
			}
		case "Exists":
			if !ok {
				return false
			}
		case "DoesNotExist":
			if ok {
				return false
			}
		}
	}
	return true
}

func hasCap(m *api.Machine, c string) bool {
	for _, x := range m.Status.Capabilities {
		if x == c {
			return true
		}
	}
	return false
}

// hasApp checks for an "app:<name>@<major>" capability.
func hasApp(m *api.Machine, app *api.AppSpec) bool {
	for _, x := range m.Status.Capabilities {
		rest, ok := strings.CutPrefix(x, "app:"+app.Name)
		if !ok {
			continue
		}
		// Attributes such as ";restore-only" do not affect placement.
		rest, _, _ = strings.Cut(rest, ";")
		if rest == "" {
			return app.MinMajor == 0
		}
		if ver, ok := strings.CutPrefix(rest, "@"); ok {
			major, _ := strconv.Atoi(strings.SplitN(ver, ".", 2)[0])
			if int32(major) >= app.MinMajor {
				return true
			}
		}
	}
	return false
}

// variantFor picks the command for an OS and architecture: an exact match,
// then the OS alone, then the default (a variant without os).
func variantFor(p *api.Program, os, arch string) *api.Variant {
	var byOS, def *api.Variant
	for i := range p.Spec.Variants {
		v := &p.Spec.Variants[i]
		switch {
		case v.OS == os && v.Arch == arch:
			return v
		case v.OS == os && v.Arch == "" && byOS == nil:
			byOS = v
		case v.OS == "" && v.Arch == "" && def == nil:
			def = v
		}
	}
	if byOS != nil {
		return byOS
	}
	return def
}

// Platform ranks: lower is better. A build that runs as a plain process
// on the machine beats one in an OS-level sandbox, which beats a virtual
// machine, which beats the portable wasm build.
const (
	rankNative = iota
	rankSandbox
	rankVM
	rankWasm
	rankNone
)

// containerCap parses "container:<os>/<arch>[;isolation=<kind>]".
func containerCap(c string) (plat, isolation string, ok bool) {
	rest, ok := strings.CutPrefix(c, "container:")
	if !ok {
		return "", "", false
	}
	plat, attrs, _ := strings.Cut(rest, ";")
	isolation = "process"
	for _, a := range strings.Split(attrs, ";") {
		if v, ok := strings.CutPrefix(a, "isolation="); ok {
			isolation = v
		}
	}
	return plat, isolation, true
}

// platformFor chooses the best of the program's builds for the machine and
// says how it would run there; ok is false when none can.
func platformFor(p *api.Program, m *api.Machine) (choice string, rank int, ok bool) {
	rank = rankNone
	native := m.Status.OS + "/" + m.Status.Arch
	consider := func(c string, r int) {
		if r < rank {
			choice, rank = c, r
		}
	}
	for _, plat := range p.Spec.Platforms {
		plat = strings.Join(strings.SplitN(plat, "/", 3)[:2], "/")
		if plat == "wasip1/wasm" {
			// a module, or the wasip1 variant of an image, which the
			// image driver runs in its wasm runtime
			if (p.Spec.Wasm != nil || p.Spec.Image != "") && hasCap(m, api.CapabilityWasm) && hasContainerDriver(m, p) {
				consider(plat+";wasm", rankWasm)
			}
			continue
		}
		if p.Spec.Image == "" && plat == native && hasCap(m, api.CapabilityExec) && variantFor(p, m.Status.OS, m.Status.Arch) != nil {
			consider(plat+";native", rankNative)
		}
		for _, c := range m.Status.Capabilities {
			cp, iso, isC := containerCap(c)
			if !isC || cp != plat || p.Spec.Image == "" {
				continue
			}
			r := rankSandbox
			if iso == "vm" {
				r = rankVM
			} else if plat == native && (iso == "process" || iso == "chroot") {
				// a chroot changes only the root directory: the build
				// still runs natively, as a plain process does
				r = rankNative
			}
			consider(plat+";isolation="+iso, r)
		}
	}
	return choice, rank, rank != rankNone
}

// hasContainerDriver: a wasm build of an image needs the image driver,
// which reports a container capability; a plain module does not.
func hasContainerDriver(m *api.Machine, p *api.Program) bool {
	if p.Spec.Wasm != nil {
		return true
	}
	for _, c := range m.Status.Capabilities {
		if strings.HasPrefix(c, "container:") {
			return true
		}
	}
	return false
}

// eligible tells whether the program can run on the machine at all.
func eligible(p *api.Program, m *api.Machine) bool {
	if m.Spec.Unschedulable || m.Status.OS == "" || !matches(p.Spec.Selector, m.Labels) {
		return false
	}
	if len(p.Spec.Platforms) > 0 {
		_, _, ok := platformFor(p, m)
		return ok
	}
	switch {
	case p.Spec.Wasm != nil:
		return hasCap(m, api.CapabilityWasm)
	case p.Spec.App != nil:
		return hasApp(m, p.Spec.App)
	case p.Spec.Image != "":
		for _, c := range m.Status.Capabilities {
			if strings.HasPrefix(c, "container:") {
				return true
			}
		}
		return false
	default:
		return hasCap(m, api.CapabilityExec) && variantFor(p, m.Status.OS, m.Status.Arch) != nil
	}
}

// platformRank is the rank of the best build for m, or rankNative when the
// program lists no platforms.
func platformRank(p *api.Program, m *api.Machine) int {
	if len(p.Spec.Platforms) == 0 {
		return rankNative
	}
	_, r, _ := platformFor(p, m)
	return r
}

func ready(m *api.Machine) bool {
	for _, c := range m.Status.Conditions {
		if c.Type == "Ready" {
			return c.Status == "True"
		}
	}
	return false
}

// resolve fills a Run's spec for the machine it is placed on.
func resolve(p *api.Program, r *api.Run, m *api.Machine) {
	r.Spec.Program = p.Name
	r.Spec.MachineName = m.Name
	r.Spec.OS = m.Status.OS
	r.Spec.RestartPolicy = p.Spec.RestartPolicy
	if r.Spec.RestartPolicy == "" {
		r.Spec.RestartPolicy = "Never"
	}
	r.Spec.Wasm, r.Spec.App, r.Spec.State, r.Spec.Image = p.Spec.Wasm, p.Spec.App, p.Spec.State, p.Spec.Image
	r.Spec.Command, r.Spec.Args, r.Spec.Env = nil, nil, nil
	r.Spec.Platform = ""
	if len(p.Spec.Platforms) > 0 {
		r.Spec.Platform, _, _ = platformFor(p, m)
		// A program with several builds runs exactly one of them here.
		if !strings.HasSuffix(r.Spec.Platform, ";wasm") {
			r.Spec.Wasm = nil
		}
		if strings.HasSuffix(r.Spec.Platform, ";native") {
			r.Spec.Image = ""
		}
	}
	// Variants give a command per OS; for an image they replace or extend
	// the image's own entrypoint and arguments.
	if r.Spec.Wasm == nil && p.Spec.App == nil {
		goos, arch := m.Status.OS, m.Status.Arch
		if strings.HasSuffix(r.Spec.Platform, ";wasm") {
			goos, arch = "wasip1", "wasm"
		}
		if v := variantFor(p, goos, arch); v != nil {
			r.Spec.Command, r.Spec.Args, r.Spec.Env = v.Command, v.Args, v.Env
		}
	}
	if r.Labels == nil {
		r.Labels = map[string]string{}
	}
	r.Labels[api.LabelMachine] = m.Name
	r.Labels[api.LabelProgram] = p.Name
	r.Labels[api.LabelOS] = m.Status.OS
}

// pick chooses a machine for one more Run of p: ready and eligible, with
// the fewest Runs of this program, then the best platform match (native
// before sandboxed before virtualised before wasm), then the highest
// preference, then the fewest Runs overall, then by name.
func pick(p *api.Program, machines []*api.Machine, perProgram, total map[string]int, exclude string) *api.Machine {
	type cand struct {
		m      *api.Machine
		rank   int
		weight int32
	}
	var cs []cand
	for _, m := range machines {
		if m.Name == exclude || !ready(m) || !eligible(p, m) {
			continue
		}
		var w int32
		for _, pr := range p.Spec.Preferred {
			if matches(pr.Selector, m.Labels) {
				w += pr.Weight
			}
		}
		cs = append(cs, cand{m, platformRank(p, m), w})
	}
	if len(cs) == 0 {
		return nil
	}
	sort.Slice(cs, func(i, j int) bool {
		a, b := cs[i], cs[j]
		if perProgram[a.m.Name] != perProgram[b.m.Name] {
			return perProgram[a.m.Name] < perProgram[b.m.Name]
		}
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		if a.weight != b.weight {
			return a.weight > b.weight
		}
		if total[a.m.Name] != total[b.m.Name] {
			return total[a.m.Name] < total[b.m.Name]
		}
		return a.m.Name < b.m.Name
	})
	return cs[0].m
}

// runName builds a Run name within the 253-character limit.
func runName(prog, suffix string) string {
	n := prog + "-" + suffix
	if len(n) > 253 {
		n = n[:253]
	}
	return strings.Trim(n, "-.")
}
