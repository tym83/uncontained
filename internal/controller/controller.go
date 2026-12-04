// Package controller places Programs on Machines as Runs, marks Machines
// NotReady when their heartbeats stop, moves Runs off machines that went
// away, and runs the two controllers the generic control plane keeps from
// kube-controller-manager: the garbage collector and the namespace
// controller.
package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
	"k8s.io/klog/v2"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
)

var (
	machinesGVR = schema.GroupVersionResource{Group: api.Group, Version: api.Version, Resource: "machines"}
	programsGVR = schema.GroupVersionResource{Group: api.Group, Version: api.Version, Resource: "programs"}
	runsGVR     = schema.GroupVersionResource{Group: api.Group, Version: api.Version, Resource: "runs"}
)

// Options of the controller.
type Options struct {
	// Grace is added to a Lease's duration before its Machine is marked
	// NotReady, so that a phone on mobile data is not flapped.
	Grace time.Duration
	// Resync is the period of full reconciles besides watch events.
	Resync time.Duration
}

type Controller struct {
	o   Options
	dyn dynamic.Interface
	kc  kubernetes.Interface

	machines, programs, runs cache.GenericLister
	kick                     chan struct{}

	// seen records when this controller saw each Lease's renewTime change,
	// on its own clock: a machine's clock may be off (a phone, a Plan 9 VM
	// without time sync), so its timestamps are not compared with ours.
	seen map[string]observation
}

type observation struct {
	renew string
	at    time.Time
}

// Run starts the controller and blocks until ctx is done.
func Run(ctx context.Context, cfg *rest.Config, o Options) error {
	if o.Resync == 0 {
		o.Resync = 5 * time.Second
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return err
	}
	kc, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return err
	}
	c := &Controller{o: o, dyn: dyn, kc: kc, kick: make(chan struct{}, 1), seen: map[string]observation{}}
	f := dynamicinformer.NewDynamicSharedInformerFactory(dyn, 10*time.Minute)
	h := cache.ResourceEventHandlerFuncs{
		AddFunc:    func(any) { c.trigger() },
		UpdateFunc: func(any, any) { c.trigger() },
		DeleteFunc: func(any) { c.trigger() },
	}
	for _, g := range []schema.GroupVersionResource{machinesGVR, programsGVR, runsGVR} {
		if _, err := f.ForResource(g).Informer().AddEventHandler(h); err != nil {
			return err
		}
	}
	c.machines, c.programs, c.runs = f.ForResource(machinesGVR).Lister(), f.ForResource(programsGVR).Lister(), f.ForResource(runsGVR).Lister()
	f.Start(ctx.Done())
	f.WaitForCacheSync(ctx.Done())
	klog.InfoS("uncontained controller started", "grace", o.Grace)
	t := time.NewTicker(o.Resync)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-c.kick:
			time.Sleep(100 * time.Millisecond)
		case <-t.C:
		}
		if err := c.reconcile(ctx); err != nil {
			klog.ErrorS(err, "reconcile")
		}
	}
}

func (c *Controller) trigger() {
	select {
	case c.kick <- struct{}{}:
	default:
	}
}

func decode[T any](obj any) (*T, error) {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return nil, fmt.Errorf("unexpected %T", obj)
	}
	b, err := json.Marshal(u.Object)
	if err != nil {
		return nil, err
	}
	var out T
	return &out, json.Unmarshal(b, &out)
}

func toUnstructured(v any) (*unstructured.Unstructured, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	u := &unstructured.Unstructured{}
	return u, u.UnmarshalJSON(b)
}

func (c *Controller) reconcile(ctx context.Context) error {
	machines, err := c.listMachines()
	if err != nil {
		return err
	}
	c.checkHeartbeats(ctx, machines)
	byName := map[string]*api.Machine{}
	for _, m := range machines {
		byName[m.Name] = m
	}
	objs, err := c.programs.List(everything())
	if err != nil {
		return err
	}
	runObjs, err := c.runs.List(everything())
	if err != nil {
		return err
	}
	runsByProgram := map[string][]*api.Run{}
	total := map[string]int{}
	for _, o := range runObjs {
		r, err := decode[api.Run](o)
		if err != nil {
			continue
		}
		owner := ""
		for _, ref := range r.OwnerReferences {
			if ref.Kind == "Program" {
				owner = r.Namespace + "/" + ref.Name + "/" + ref.UID
			}
		}
		runsByProgram[owner] = append(runsByProgram[owner], r)
		if r.Status.Phase != api.PhaseSucceeded && r.Status.Phase != api.PhaseFailed {
			total[r.Spec.MachineName]++
		}
	}
	for _, o := range objs {
		p, err := decode[api.Program](o)
		if err != nil || p.DeletionTimestamp != "" {
			continue
		}
		runs := runsByProgram[p.Namespace+"/"+p.Name+"/"+p.UID]
		if err := c.reconcileProgram(ctx, p, runs, machines, byName, total); err != nil {
			klog.ErrorS(err, "program", "namespace", p.Namespace, "name", p.Name)
		}
	}
	return nil
}

func everything() labels.Selector { return labels.Everything() }

func (c *Controller) listMachines() ([]*api.Machine, error) {
	objs, err := c.machines.List(everything())
	if err != nil {
		return nil, err
	}
	var out []*api.Machine
	for _, o := range objs {
		m, err := decode[api.Machine](o)
		if err == nil {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// checkHeartbeats marks a Machine NotReady when its Lease has not been
// renewed for its duration plus the grace period.
func (c *Controller) checkHeartbeats(ctx context.Context, machines []*api.Machine) {
	leases, err := c.kc.CoordinationV1().Leases(api.SystemNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		klog.ErrorS(err, "list leases")
		return
	}
	byName := map[string]*coordinationv1.Lease{}
	for i := range leases.Items {
		byName[leases.Items[i].Name] = &leases.Items[i]
	}
	for _, m := range machines {
		l := byName[m.Name]
		limit := 40*time.Second + c.o.Grace
		renew := ""
		if l != nil && l.Spec.RenewTime != nil {
			renew = l.Spec.RenewTime.Format(time.RFC3339Nano)
			if l.Spec.LeaseDurationSeconds != nil {
				limit = time.Duration(*l.Spec.LeaseDurationSeconds)*time.Second + c.o.Grace
			}
		} else {
			renew = m.Status.LastHeartbeat
		}
		o, ok := c.seen[m.Name]
		if !ok || o.renew != renew {
			o = observation{renew: renew, at: time.Now()}
			c.seen[m.Name] = o
		}
		if !ready(m) {
			continue
		}
		age := time.Since(o.at)
		if age <= limit {
			continue
		}
		msg := fmt.Sprintf("no heartbeat for %s (limit %s)", age.Round(time.Second), limit)
		klog.InfoS("machine not ready", "machine", m.Name, "reason", msg)
		patch := map[string]any{"status": map[string]any{"conditions": []api.Condition{{
			Type: "Ready", Status: "False", Reason: "HeartbeatTimeout", Message: msg,
			LastTransitionTime: time.Now().UTC().Format(time.RFC3339),
		}}}}
		b, _ := json.Marshal(patch)
		if _, err := c.dyn.Resource(machinesGVR).Patch(ctx, m.Name, types.MergePatchType, b, metav1.PatchOptions{}, "status"); err != nil {
			klog.ErrorS(err, "mark not ready", "machine", m.Name)
		}
		m.Status.Conditions = []api.Condition{{Type: "Ready", Status: "False"}}
	}
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

func (c *Controller) reconcileProgram(ctx context.Context, p *api.Program, runs []*api.Run, machines []*api.Machine, byName map[string]*api.Machine, total map[string]int) error {
	perProgram := map[string]int{}
	for _, r := range runs {
		perProgram[r.Spec.MachineName]++
	}
	if p.Spec.Replicas == nil {
		// One Run per eligible machine.
		have := map[string]*api.Run{}
		for _, r := range runs {
			have[r.Spec.MachineName] = r
		}
		for _, m := range machines {
			if !eligible(p, m) {
				continue
			}
			if r, ok := have[m.Name]; ok {
				if err := c.fixup(ctx, p, r, m); err != nil {
					return err
				}
				delete(have, m.Name)
				continue
			}
			if err := c.createRun(ctx, p, runName(p.Name, m.Name), m); err != nil {
				return err
			}
		}
		for _, r := range have {
			if err := c.deleteRun(ctx, r, "machine no longer matches"); err != nil {
				return err
			}
		}
	} else {
		n := int(*p.Spec.Replicas)
		byIndex := map[int]*api.Run{}
		for _, r := range runs {
			i, err := strconv.Atoi(r.Labels["uncontained.dev/index"])
			if err != nil || i >= n {
				if err := c.deleteRun(ctx, r, "scaled down"); err != nil {
					return err
				}
				continue
			}
			byIndex[i] = r
		}
		for i := 0; i < n; i++ {
			r, ok := byIndex[i]
			if !ok {
				m := pick(p, machines, perProgram, total, "")
				if m == nil {
					continue
				}
				if err := c.createRun(ctx, p, runName(p.Name, strconv.Itoa(i)), m, i); err != nil {
					return err
				}
				perProgram[m.Name]++
				total[m.Name]++
				continue
			}
			if r.Status.Phase == api.PhaseSucceeded || (r.Status.Phase == api.PhaseFailed && r.Spec.RestartPolicy == "Never") {
				continue
			}
			m := byName[r.Spec.MachineName]
			if m != nil && (ready(m) || !eligible(p, m)) && eligible(p, m) {
				if err := c.fixup(ctx, p, r, m); err != nil {
					return err
				}
				continue
			}
			// The machine is gone, not ready or no longer eligible: move.
			reason := "machine " + r.Spec.MachineName + " is gone"
			if m != nil && !ready(m) {
				reason = "machine " + r.Spec.MachineName + " is NotReady"
			} else if m != nil {
				reason = "machine " + r.Spec.MachineName + " no longer matches"
			}
			to := pick(p, machines, perProgram, total, r.Spec.MachineName)
			if to == nil {
				continue
			}
			klog.InfoS("rescheduling run", "run", r.Namespace+"/"+r.Name, "from", r.Spec.MachineName, "to", to.Name, "reason", reason)
			perProgram[r.Spec.MachineName]--
			perProgram[to.Name]++
			total[to.Name]++
			if err := c.place(ctx, p, r, to, "rescheduled: "+reason); err != nil {
				return err
			}
		}
	}
	return c.programStatus(ctx, p, runs)
}

// fixup re-resolves a Run whose machine was changed by hand
// (kubectl uncontained move) or whose labels lag behind its spec.
func (c *Controller) fixup(ctx context.Context, p *api.Program, r *api.Run, m *api.Machine) error {
	if r.Labels[api.LabelMachine] == m.Name && r.Spec.OS == m.Status.OS {
		return nil
	}
	return c.place(ctx, p, r, m, "moved to "+m.Name)
}

// place points a Run at a machine with one patch of labels and spec, so
// that the old machine's watch drops it and the new one's picks it up.
func (c *Controller) place(ctx context.Context, p *api.Program, r *api.Run, m *api.Machine, msg string) error {
	resolve(p, r, m)
	spec := map[string]any{
		"program": r.Spec.Program, "machineName": r.Spec.MachineName, "os": r.Spec.OS,
		"command": nullable(r.Spec.Command), "args": nullable(r.Spec.Args), "env": nullable(r.Spec.Env),
		"wasm": nullable(r.Spec.Wasm), "app": nullable(r.Spec.App), "state": nullable(r.Spec.State), "image": nullable(r.Spec.Image),
		"platform":      nullable(r.Spec.Platform),
		"restartPolicy": r.Spec.RestartPolicy,
	}
	patch, _ := json.Marshal(map[string]any{"metadata": map[string]any{"labels": r.Labels}, "spec": spec})
	if _, err := c.dyn.Resource(runsGVR).Namespace(r.Namespace).Patch(ctx, r.Name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return err
	}
	st, _ := json.Marshal(map[string]any{"status": map[string]any{"message": msg}})
	_, err := c.dyn.Resource(runsGVR).Namespace(r.Namespace).Patch(ctx, r.Name, types.MergePatchType, st, metav1.PatchOptions{}, "status")
	return err
}

func nullable[T any](v T) any {
	b, _ := json.Marshal(v)
	if string(b) == "null" || string(b) == "[]" {
		return nil
	}
	return v
}

func (c *Controller) createRun(ctx context.Context, p *api.Program, name string, m *api.Machine, index ...int) error {
	t, f := true, true
	r := &api.Run{
		TypeMeta: api.TypeMeta{APIVersion: api.APIVersion, Kind: "Run"},
		ObjectMeta: api.ObjectMeta{Name: name, Namespace: p.Namespace, OwnerReferences: []api.OwnerReference{{
			APIVersion: api.APIVersion, Kind: "Program", Name: p.Name, UID: p.UID, Controller: &t, BlockOwnerDeletion: &f,
		}}},
	}
	resolve(p, r, m)
	if len(index) > 0 {
		r.Labels["uncontained.dev/index"] = strconv.Itoa(index[0])
	}
	u, err := toUnstructured(r)
	if err != nil {
		return err
	}
	_, err = c.dyn.Resource(runsGVR).Namespace(p.Namespace).Create(ctx, u, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return nil
	}
	if err != nil {
		return err
	}
	klog.InfoS("run created", "run", p.Namespace+"/"+name, "machine", m.Name, "os", m.Status.OS)
	st, _ := json.Marshal(map[string]any{"status": map[string]any{"phase": api.PhasePending, "message": "placed on " + m.Name}})
	_, err = c.dyn.Resource(runsGVR).Namespace(p.Namespace).Patch(ctx, name, types.MergePatchType, st, metav1.PatchOptions{}, "status")
	return err
}

func (c *Controller) deleteRun(ctx context.Context, r *api.Run, why string) error {
	klog.InfoS("deleting run", "run", r.Namespace+"/"+r.Name, "reason", why)
	err := c.dyn.Resource(runsGVR).Namespace(r.Namespace).Delete(ctx, r.Name, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func (c *Controller) programStatus(ctx context.Context, p *api.Program, runs []*api.Run) error {
	var s api.ProgramStatus
	for _, r := range runs {
		s.Runs++
		switch r.Status.Phase {
		case api.PhaseRunning:
			s.Running++
		case api.PhaseSucceeded, api.PhaseFailed:
			s.Finished++
		}
	}
	s.ObservedGeneration = p.Generation
	if s == p.Status {
		return nil
	}
	b, _ := json.Marshal(map[string]any{"status": s})
	_, err := c.dyn.Resource(programsGVR).Namespace(p.Namespace).Patch(ctx, p.Name, types.MergePatchType, b, metav1.PatchOptions{}, "status")
	return err
}
