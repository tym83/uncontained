package main

import (
	"context"
	"reflect"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/tools/cache"
	"k8s.io/klog/v2"
)

// Objects of the core that the module's own admission reads from its own
// storage. Admission of a delegated request runs in the module only, so
// webhooks, admission policies and quotas registered in the core have to be
// there as well. Resource quotas carry their status too: the quota
// controller computes usage in the core (through delegation), and the
// module's quota admission checks against it.
var copied = []struct {
	group, resource string
	status          bool
}{
	{"admissionregistration.k8s.io", "validatingwebhookconfigurations", false},
	{"admissionregistration.k8s.io", "mutatingwebhookconfigurations", false},
	{"admissionregistration.k8s.io", "validatingadmissionpolicies", false},
	{"admissionregistration.k8s.io", "validatingadmissionpolicybindings", false},
	{"admissionregistration.k8s.io", "mutatingadmissionpolicies", false},
	{"admissionregistration.k8s.io", "mutatingadmissionpolicybindings", false},
	{"", "resourcequotas", true},
}

type copier struct {
	gvr    schema.GroupVersionResource
	status bool
	mod    dynamic.Interface
	core   dynamic.Interface
	// written is the status last copied into the module, per object: a
	// different status in the module was written by the module itself
	// (quota admission charging a new pod) and goes back to the core.
	written sync.Map
}

// startGeneric starts a copier for every resource above that both the
// core and the module serve, in the core's preferred version.
func startGeneric(ctx context.Context, coreDyn, modDyn dynamic.Interface, coreDisc, modDisc discovery.DiscoveryInterface) []cache.InformerSynced {
	f := dynamicinformer.NewDynamicSharedInformerFactory(coreDyn, 10*time.Minute)
	var synced []cache.InformerSynced
	for _, c := range copied {
		gvr, ok := preferred(coreDisc, c.group, c.resource)
		if !ok {
			continue
		}
		if !serves(modDisc, gvr) {
			klog.InfoS("module does not serve resource, not copying", "resource", gvr.String())
			continue
		}
		cp := &copier{gvr: gvr, status: c.status, mod: modDyn, core: coreDyn}
		inf := f.ForResource(gvr).Informer()
		_, _ = inf.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc:    func(o any) { cp.apply(ctx, o.(*unstructured.Unstructured)) },
			UpdateFunc: func(_, o any) { cp.apply(ctx, o.(*unstructured.Unstructured)) },
			DeleteFunc: func(o any) {
				if t, ok := o.(cache.DeletedFinalStateUnknown); ok {
					o = t.Obj
				}
				if u, ok := o.(*unstructured.Unstructured); ok {
					cp.delete(ctx, u)
				}
			},
		})
		synced = append(synced, inf.HasSynced)
		klog.InfoS("copying from the core into the module", "resource", gvr.String())
		if c.status {
			back := dynamicinformer.NewFilteredDynamicSharedInformerFactory(modDyn, 10*time.Minute, "", func(o *metav1.ListOptions) {
				o.LabelSelector = managedBy + "=true"
			})
			bi := back.ForResource(gvr).Informer()
			_, _ = bi.AddEventHandler(cache.ResourceEventHandlerFuncs{
				UpdateFunc: func(_, o any) { cp.statusBack(ctx, o.(*unstructured.Unstructured)) },
			})
			back.Start(ctx.Done())
			synced = append(synced, bi.HasSynced)
		}
	}
	f.Start(ctx.Done())
	return synced
}

func preferred(d discovery.DiscoveryInterface, group, resource string) (schema.GroupVersionResource, bool) {
	groups, err := d.ServerGroups()
	if err != nil {
		return schema.GroupVersionResource{}, false
	}
	for _, g := range groups.Groups {
		if g.Name != group {
			continue
		}
		versions := append([]metav1.GroupVersionForDiscovery{g.PreferredVersion}, g.Versions...)
		for _, v := range versions {
			gvr := schema.GroupVersionResource{Group: group, Version: v.Version, Resource: resource}
			if serves(d, gvr) {
				return gvr, true
			}
		}
	}
	return schema.GroupVersionResource{}, false
}

func serves(d discovery.DiscoveryInterface, gvr schema.GroupVersionResource) bool {
	list, err := d.ServerResourcesForGroupVersion(gvr.GroupVersion().String())
	if err != nil {
		return false
	}
	for _, r := range list.APIResources {
		if r.Name == gvr.Resource {
			return true
		}
	}
	return false
}

func (c *copier) client(ns string) dynamic.ResourceInterface {
	if ns == "" {
		return c.mod.Resource(c.gvr)
	}
	return c.mod.Resource(c.gvr).Namespace(ns)
}

// desired is the core's object without its server-side metadata and
// status, labelled as copied.
func desired(src *unstructured.Unstructured) *unstructured.Unstructured {
	out := &unstructured.Unstructured{Object: map[string]any{}}
	for k, v := range src.Object {
		if k != "metadata" && k != "status" {
			out.Object[k] = v
		}
	}
	labels := map[string]string{managedBy: "true"}
	for k, v := range src.GetLabels() {
		labels[k] = v
	}
	out.SetName(src.GetName())
	out.SetNamespace(src.GetNamespace())
	out.SetLabels(labels)
	out.SetAnnotations(src.GetAnnotations())
	return out
}

func (c *copier) apply(ctx context.Context, src *unstructured.Unstructured) {
	name := src.GetNamespace() + "/" + src.GetName()
	want := desired(src)
	cl := c.client(src.GetNamespace())
	cur, err := cl.Get(ctx, src.GetName(), metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		cur, err = cl.Create(ctx, want, metav1.CreateOptions{})
		logErr(err, "create "+c.gvr.Resource, name)
	case err == nil:
		if !sameContent(cur, want) {
			want.SetResourceVersion(cur.GetResourceVersion())
			cur, err = cl.Update(ctx, want, metav1.UpdateOptions{})
			logErr(err, "update "+c.gvr.Resource, name)
		}
	default:
		logErr(err, "get "+c.gvr.Resource, name)
	}
	if err != nil || !c.status {
		return
	}
	st, ok := src.Object["status"]
	if !ok {
		return
	}
	c.written.Store(name, st)
	if reflect.DeepEqual(cur.Object["status"], st) {
		return
	}
	cur.Object["status"] = st
	_, err = cl.UpdateStatus(ctx, cur, metav1.UpdateOptions{})
	logErr(err, "update status "+c.gvr.Resource, name)
}

// statusBack copies a status the module wrote itself into the core.
func (c *copier) statusBack(ctx context.Context, m *unstructured.Unstructured) {
	name := m.GetNamespace() + "/" + m.GetName()
	st, ok := m.Object["status"]
	if !ok {
		return
	}
	if w, ok := c.written.Load(name); ok && reflect.DeepEqual(w, st) {
		return
	}
	cl := c.core.Resource(c.gvr).Namespace(m.GetNamespace())
	cur, err := cl.Get(ctx, m.GetName(), metav1.GetOptions{})
	if err != nil {
		logErr(err, "get core "+c.gvr.Resource, name)
		return
	}
	if reflect.DeepEqual(cur.Object["status"], st) {
		return
	}
	cur.Object["status"] = st
	c.written.Store(name, st)
	_, err = cl.UpdateStatus(ctx, cur, metav1.UpdateOptions{})
	logErr(err, "update core status "+c.gvr.Resource, name)
}

func sameContent(cur, want *unstructured.Unstructured) bool {
	for k, v := range want.Object {
		if k == "metadata" {
			continue
		}
		if !reflect.DeepEqual(cur.Object[k], v) {
			return false
		}
	}
	return equalMaps(cur.GetLabels(), want.GetLabels()) && equalMaps(cur.GetAnnotations(), want.GetAnnotations())
}

func (c *copier) delete(ctx context.Context, src *unstructured.Unstructured) {
	cl := c.client(src.GetNamespace())
	cur, err := cl.Get(ctx, src.GetName(), metav1.GetOptions{})
	if err != nil || cur.GetLabels()[managedBy] != "true" {
		return
	}
	err = cl.Delete(ctx, src.GetName(), metav1.DeleteOptions{})
	logErr(err, "delete "+c.gvr.Resource, src.GetNamespace()+"/"+src.GetName())
}
