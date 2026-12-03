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

// eligible tells whether the program can run on the machine at all.
func eligible(p *api.Program, m *api.Machine) bool {
	if m.Spec.Unschedulable || m.Status.OS == "" || !matches(p.Spec.Selector, m.Labels) {
		return false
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
	if p.Spec.Wasm == nil && p.Spec.App == nil && p.Spec.Image == "" {
		if v := variantFor(p, m.Status.OS, m.Status.Arch); v != nil {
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
// the fewest Runs of this program, then the highest preference, then the
// fewest Runs overall, then by name.
func pick(p *api.Program, machines []*api.Machine, perProgram, total map[string]int, exclude string) *api.Machine {
	type cand struct {
		m      *api.Machine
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
		cs = append(cs, cand{m, w})
	}
	if len(cs) == 0 {
		return nil
	}
	sort.Slice(cs, func(i, j int) bool {
		a, b := cs[i], cs[j]
		if perProgram[a.m.Name] != perProgram[b.m.Name] {
			return perProgram[a.m.Name] < perProgram[b.m.Name]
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
