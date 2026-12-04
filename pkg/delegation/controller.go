package delegation

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/transport"
	"k8s.io/klog/v2"
	"sigs.k8s.io/yaml"

	"github.com/tym83/uncontained/pkg/chain"
)

//go:embed crd.yaml
var crdYAML []byte

var (
	gvrRD  = schema.GroupVersionResource{Group: "uncontained.dev", Version: "v1alpha1", Resource: "resourcedelegations"}
	gvrCRD = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
	gvrAS  = schema.GroupVersionResource{Group: "apiregistration.k8s.io", Version: "v1", Resource: "apiservices"}
)

const probeInterval = 10 * time.Second

// start installs the ResourceDelegation CRD, follows the objects, and
// keeps the Available condition of ResourceDelegations and of remote
// APIServices up to date. The generic control plane disables the
// aggregator's remote availability controller, which needs Services and
// EndpointSlices; without an Available condition the aggregator refuses to
// proxy, so this loop stands in for it, probing the backend's discovery
// document as that controller does.
func (d *delegator) start(ctx context.Context, s chain.Start) error {
	d.ctx = ctx
	if iss, err := newTokenIssuer(s.ServiceAccountIssuer, s.ServiceAccountSigningKeyFile, s.APIAudiences); err == nil {
		d.issuer.Store(iss)
	} else {
		klog.InfoS("delegation: pod-bound tokens disabled", "reason", err)
	}
	dc, err := dynamic.NewForConfig(s.Loopback)
	if err != nil {
		return err
	}
	go func() {
		for {
			if err := ensureCRD(ctx, dc); err == nil {
				break
			} else {
				klog.ErrorS(err, "delegation: installing the ResourceDelegation CRD, retrying")
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
		// The CRD must be established before its informer lists.
		time.Sleep(2 * time.Second)
		f := dynamicinformer.NewDynamicSharedInformerFactory(dc, 5*time.Minute)
		inf := f.ForResource(gvrRD).Informer()
		resync := func() { d.rebuild(inf.GetStore(), s) }
		_, _ = inf.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc:    func(any) { resync() },
			UpdateFunc: func(_, _ any) { resync() },
			DeleteFunc: func(any) { resync() },
		})
		f.Start(ctx.Done())
		cache.WaitForCacheSync(ctx.Done(), inf.HasSynced)
		resync()
		klog.InfoS("delegation: following ResourceDelegations")
		t := time.NewTicker(probeInterval)
		defer t.Stop()
		for {
			d.probeDelegations(ctx, dc)
			d.probeAPIServices(ctx, dc, s)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return nil
}

func ensureCRD(ctx context.Context, dc dynamic.Interface) error {
	var obj map[string]any
	if err := yaml.Unmarshal(crdYAML, &obj); err != nil {
		return err
	}
	_, err := dc.Resource(gvrCRD).Create(ctx, &unstructured.Unstructured{Object: obj}, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return nil
	}
	return err
}

// rebuild makes a new routing table from the objects, reusing backends
// whose spec did not change so that their availability survives.
func (d *delegator) rebuild(store cache.Store, s chain.Start) {
	old := d.current.Load()
	prev := map[string]*backend{}
	if old != nil {
		for _, b := range old.backends {
			prev[b.name] = b
		}
	}
	objs := store.List()
	sort.Slice(objs, func(i, j int) bool {
		return objs[i].(*unstructured.Unstructured).GetName() < objs[j].(*unstructured.Unstructured).GetName()
	})
	t := &table{routes: map[string]*backend{}}
	for _, o := range objs {
		u := o.(*unstructured.Unstructured)
		var sp spec
		raw, _ := json.Marshal(u.Object["spec"])
		if err := json.Unmarshal(raw, &sp); err != nil {
			klog.ErrorS(err, "delegation: bad spec", "name", u.GetName())
			continue
		}
		b := prev[u.GetName()]
		if b == nil || !b.same(sp) {
			nb, err := newBackend(u.GetName(), sp, s.ProxyClientCert, s.ProxyClientKey)
			if err != nil {
				klog.ErrorS(err, "delegation: backend", "name", u.GetName())
				continue
			}
			if b != nil {
				nb.available.Store(b.available.Load())
			} else {
				// Do not wait for the next tick to start serving.
				go func(b *backend) { b.available.Store(probe(b.rt, b.base.String()+b.spec.gvPath()) == nil) }(nb)
			}
			b = nb
		}
		b.spec = sp
		t.backends = append(t.backends, b)
		for _, r := range sp.Resources {
			k := routeKey(sp.Group, sp.Version, r)
			if other, taken := t.routes[k]; taken {
				klog.InfoS("delegation: resource claimed twice, first wins", "resource", k, "kept", other.name, "ignored", b.name)
				continue
			}
			t.routes[k] = b
		}
	}
	d.current.Store(t)
	klog.InfoS("delegation: routing table", "backends", len(t.backends), "resources", len(t.routes))
}

// probe GETs path on the backend as the aggregator's availability
// controller does: system:kube-aggregator in system:masters.
func probe(rt http.RoundTripper, url string) error {
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	transport.SetAuthProxyHeaders(req, "system:kube-aggregator", "", []string{"system:masters"}, nil)
	c := &http.Client{Transport: rt, Timeout: 5 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("bad status from %s: %d", url, resp.StatusCode)
	}
	return nil
}

func (d *delegator) probeDelegations(ctx context.Context, dc dynamic.Interface) {
	t := d.current.Load()
	if t == nil {
		return
	}
	for _, b := range t.backends {
		err := probe(b.rt, b.base.String()+b.spec.gvPath())
		was := b.available.Swap(err == nil)
		if was != (err == nil) {
			klog.InfoS("delegation: backend availability changed", "name", b.name, "available", err == nil, "err", err)
		}
		setCondition(ctx, dc, gvrRD, b.name, err)
	}
}

// probeAPIServices sets Available on APIServices that point at a service.
func (d *delegator) probeAPIServices(ctx context.Context, dc dynamic.Interface, s chain.Start) {
	list, err := dc.Resource(gvrAS).List(ctx, metav1.ListOptions{})
	if err != nil {
		return
	}
	for _, as := range list.Items {
		svc, ok, _ := unstructured.NestedMap(as.Object, "spec", "service")
		if !ok || svc == nil {
			continue
		}
		var sp struct {
			Group                 string  `json:"group"`
			Version               string  `json:"version"`
			Service               service `json:"service"`
			CABundle              []byte  `json:"caBundle"`
			InsecureSkipTLSVerify bool    `json:"insecureSkipTLSVerify"`
		}
		raw, _ := json.Marshal(as.Object["spec"])
		if json.Unmarshal(raw, &sp) != nil {
			continue
		}
		port := sp.Service.Port
		if port == 0 {
			port = 443
		}
		host := sp.Service.Name + "." + sp.Service.Namespace + ".svc"
		rt, err := transport.New(&transport.Config{TLS: transport.TLSConfig{
			CAData: sp.CABundle, CertFile: s.ProxyClientCert, KeyFile: s.ProxyClientKey,
			ServerName: host, Insecure: sp.InsecureSkipTLSVerify,
		}})
		if err == nil {
			err = probe(rt, fmt.Sprintf("https://%s:%d/apis/%s/%s", host, port, sp.Group, sp.Version))
		}
		setCondition(ctx, dc, gvrAS, as.GetName(), err)
	}
}

// setCondition writes the Available condition when it changes.
func setCondition(ctx context.Context, dc dynamic.Interface, gvr schema.GroupVersionResource, name string, probeErr error) {
	obj, err := dc.Resource(gvr).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return
	}
	status, reason, msg := "True", "Passed", "all checks passed"
	if probeErr != nil {
		status, reason, msg = "False", "FailedDiscoveryCheck", probeErr.Error()
	}
	conds, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	var out []any
	for _, c := range conds {
		m, _ := c.(map[string]any)
		if m["type"] == "Available" {
			if m["status"] == status && m["reason"] == reason && m["message"] == msg {
				return
			}
			continue
		}
		out = append(out, c)
	}
	out = append(out, map[string]any{
		"type": "Available", "status": status, "reason": reason, "message": msg,
		"lastTransitionTime": time.Now().UTC().Format(time.RFC3339),
	})
	if err := unstructured.SetNestedSlice(obj.Object, out, "status", "conditions"); err != nil {
		return
	}
	if _, err := dc.Resource(gvr).UpdateStatus(ctx, obj, metav1.UpdateOptions{}); err != nil {
		klog.V(2).InfoS("delegation: status update", "resource", gvr.Resource, "name", name, "err", err)
	}
}
