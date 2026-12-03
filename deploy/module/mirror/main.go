// unc-module-mirror copies namespaces and service accounts (and, in
// generic.go, admission webhooks, admission policies and resource quotas)
// from the core
// into the container module, so that the module's stock kube-apiserver
// admits pods (NamespaceLifecycle, ServiceAccount and PodSecurity admission
// read them from its own storage) while their lifecycle stays owned by the
// core. A namespace deleted in the core is deleted and finalized in the
// module: by then the core's namespace controller has already deleted the
// namespace's pods and other delegated objects through the core.
package main

import (
	"context"
	"flag"
	"os"
	"os/signal"
	"syscall"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2"
)

const managedBy = "uncontained.dev/mirrored-from-core"

func main() {
	coreKC := flag.String("core-kubeconfig", "", "kubeconfig of the core")
	modKC := flag.String("module-kubeconfig", "", "kubeconfig of the module's kube-apiserver (direct, not through the core)")
	klog.InitFlags(nil)
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	coreCfg, modCfg := mustConfig(*coreKC), mustConfig(*modKC)
	core := kubernetes.NewForConfigOrDie(coreCfg)
	mod := kubernetes.NewForConfigOrDie(modCfg)
	f := informers.NewSharedInformerFactory(core, 10*time.Minute)
	m := &mirror{mod: mod}

	nsInf := f.Core().V1().Namespaces().Informer()
	_, _ = nsInf.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(o any) { m.namespace(ctx, o.(*corev1.Namespace)) },
		UpdateFunc: func(_, o any) { m.namespace(ctx, o.(*corev1.Namespace)) },
		DeleteFunc: func(o any) {
			if t, ok := o.(cache.DeletedFinalStateUnknown); ok {
				o = t.Obj
			}
			if ns, ok := o.(*corev1.Namespace); ok {
				m.deleteNamespace(ctx, ns.Name)
			}
		},
	})
	saInf := f.Core().V1().ServiceAccounts().Informer()
	_, _ = saInf.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(o any) { m.serviceAccount(ctx, o.(*corev1.ServiceAccount)) },
		UpdateFunc: func(_, o any) { m.serviceAccount(ctx, o.(*corev1.ServiceAccount)) },
		DeleteFunc: func(o any) {
			if t, ok := o.(cache.DeletedFinalStateUnknown); ok {
				o = t.Obj
			}
			if sa, ok := o.(*corev1.ServiceAccount); ok {
				err := mod.CoreV1().ServiceAccounts(sa.Namespace).Delete(ctx, sa.Name, metav1.DeleteOptions{})
				logErr(err, "delete serviceaccount", sa.Namespace+"/"+sa.Name)
			}
		},
	})
	f.Start(ctx.Done())
	cache.WaitForCacheSync(ctx.Done(), nsInf.HasSynced, saInf.HasSynced)
	klog.InfoS("mirroring namespaces and service accounts from the core into the module")
	synced := startGeneric(ctx, dynamic.NewForConfigOrDie(coreCfg), dynamic.NewForConfigOrDie(modCfg),
		core.Discovery(), mod.Discovery())
	cache.WaitForCacheSync(ctx.Done(), synced...)
	// Namespaces that exist only in the module (deleted in the core while
	// the mirror was down) are deleted too, except the module's own system
	// namespaces.
	go func() {
		for {
			list, err := mod.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
			if err == nil {
				for _, ns := range list.Items {
					if _, exists, _ := nsInf.GetStore().GetByKey(ns.Name); !exists && ns.Labels[managedBy] == "true" {
						m.deleteNamespace(ctx, ns.Name)
					}
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Minute):
			}
		}
	}()
	<-ctx.Done()
}

type mirror struct{ mod kubernetes.Interface }

func mustConfig(path string) *rest.Config {
	cfg, err := clientcmd.BuildConfigFromFlags("", path)
	if err != nil {
		klog.Fatal(err)
	}
	cfg.QPS, cfg.Burst = 50, 100
	return cfg
}

func logErr(err error, what, name string) {
	if err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
		klog.ErrorS(err, what, "name", name)
	}
}

func copyMeta(src metav1.ObjectMeta) metav1.ObjectMeta {
	labels := map[string]string{managedBy: "true"}
	for k, v := range src.Labels {
		labels[k] = v
	}
	return metav1.ObjectMeta{Name: src.Name, Namespace: src.Namespace, Labels: labels, Annotations: src.Annotations}
}

func (m *mirror) namespace(ctx context.Context, ns *corev1.Namespace) {
	if ns.DeletionTimestamp != nil {
		// The core's namespace controller empties it (through the core,
		// so delegated objects go too); delete in the module only at the
		// end, so that the module does not refuse those deletions.
		return
	}
	want := &corev1.Namespace{ObjectMeta: copyMeta(ns.ObjectMeta)}
	cur, err := m.mod.CoreV1().Namespaces().Get(ctx, ns.Name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		_, err = m.mod.CoreV1().Namespaces().Create(ctx, want, metav1.CreateOptions{})
		logErr(err, "create namespace", ns.Name)
		if err == nil {
			klog.InfoS("namespace mirrored", "name", ns.Name)
		}
	case err == nil:
		if equalMaps(cur.Labels, want.Labels) && equalMaps(cur.Annotations, want.Annotations) {
			return
		}
		cur.Labels, cur.Annotations = want.Labels, want.Annotations
		_, err = m.mod.CoreV1().Namespaces().Update(ctx, cur, metav1.UpdateOptions{})
		logErr(err, "update namespace", ns.Name)
	default:
		logErr(err, "get namespace", ns.Name)
	}
}

func (m *mirror) deleteNamespace(ctx context.Context, name string) {
	err := m.mod.CoreV1().Namespaces().Delete(ctx, name, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return
	}
	logErr(err, "delete namespace", name)
	// The module runs no namespace controller of its own: finalize here.
	for i := 0; i < 30; i++ {
		ns, err := m.mod.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			break
		}
		if err == nil {
			ns.Spec.Finalizers = nil
			_, err = m.mod.CoreV1().Namespaces().Finalize(ctx, ns, metav1.UpdateOptions{})
			if err == nil {
				break
			}
		}
		time.Sleep(time.Second)
	}
	klog.InfoS("namespace removed from the module", "name", name)
}

func (m *mirror) serviceAccount(ctx context.Context, sa *corev1.ServiceAccount) {
	want := &corev1.ServiceAccount{ObjectMeta: copyMeta(sa.ObjectMeta), AutomountServiceAccountToken: sa.AutomountServiceAccountToken,
		ImagePullSecrets: sa.ImagePullSecrets}
	cur, err := m.mod.CoreV1().ServiceAccounts(sa.Namespace).Get(ctx, sa.Name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		_, err = m.mod.CoreV1().ServiceAccounts(sa.Namespace).Create(ctx, want, metav1.CreateOptions{})
		logErr(err, "create serviceaccount", sa.Namespace+"/"+sa.Name)
	case err == nil:
		if equalMaps(cur.Labels, want.Labels) && equalMaps(cur.Annotations, want.Annotations) &&
			ptrEq(cur.AutomountServiceAccountToken, want.AutomountServiceAccountToken) {
			return
		}
		cur.Labels, cur.Annotations, cur.AutomountServiceAccountToken = want.Labels, want.Annotations, want.AutomountServiceAccountToken
		cur.ImagePullSecrets = want.ImagePullSecrets
		_, err = m.mod.CoreV1().ServiceAccounts(sa.Namespace).Update(ctx, cur, metav1.UpdateOptions{})
		logErr(err, "update serviceaccount", sa.Namespace+"/"+sa.Name)
	default:
		logErr(err, "get serviceaccount", sa.Namespace+"/"+sa.Name)
	}
}

func equalMaps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func ptrEq(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
