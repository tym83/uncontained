//go:build !js

package controller

import (
	"context"
	"fmt"
	"time"

	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/util/wait"
	cacheddiscovery "k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/metadata/metadatainformer"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/controller-manager/pkg/informerfactory"
	"k8s.io/klog/v2"
	"k8s.io/kubernetes/pkg/controller/garbagecollector"
	namespacecontroller "k8s.io/kubernetes/pkg/controller/namespace"
)

// RunKubeControllers runs the garbage collector and the namespace
// controller, wired as kube-controller-manager wires them.
func RunKubeControllers(ctx context.Context, base *rest.Config) error {
	cfg := rest.CopyConfig(base)
	cfg.QPS, cfg.Burst = 100, 200
	kc, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return err
	}
	md, err := metadata.NewForConfig(cfg)
	if err != nil {
		return err
	}
	trim := func(obj any) (any, error) {
		if a, err := meta.Accessor(obj); err == nil && a.GetManagedFields() != nil {
			a.SetManagedFields(nil)
		}
		return obj, nil
	}
	shared := informers.NewSharedInformerFactoryWithOptions(kc, 12*time.Hour, informers.WithTransform(trim))
	mdInformers := metadatainformer.NewSharedInformerFactoryWithOptions(md, 12*time.Hour, metadatainformer.WithTransform(trim))
	factory := informerfactory.NewInformerFactory(shared, mdInformers)

	cached := cacheddiscovery.NewMemCacheClient(kc.Discovery())
	mapper := restmapper.NewDeferredDiscoveryRESTMapper(cached)
	go wait.Until(mapper.Reset, 30*time.Second, ctx.Done())

	started := make(chan struct{})
	gb := garbagecollector.NewDependencyGraphBuilder(ctx, md, mapper, garbagecollector.DefaultIgnoredResources(), factory, started)
	gc, err := garbagecollector.NewComposedGarbageCollector(ctx, kc, md, mapper, gb)
	if err != nil {
		return fmt.Errorf("garbage collector: %w", err)
	}
	nc := namespacecontroller.NewNamespaceController(ctx, kc, md, kc.Discovery().ServerPreferredNamespacedResources,
		shared.Core().V1().Namespaces(), 5*time.Minute, v1.FinalizerKubernetes)

	go gc.Run(ctx, 20, 30*time.Second)
	go gc.Sync(ctx, kc.Discovery(), 30*time.Second)
	go nc.Run(ctx, 10)
	factory.Start(ctx.Done())
	close(started)
	klog.InfoS("garbage collector and namespace controller started")
	<-ctx.Done()
	return nil
}
