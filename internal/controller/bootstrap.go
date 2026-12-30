//go:build !js

package controller

import (
	"context"
	"fmt"
	"io/fs"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiextensionsclient "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	"sigs.k8s.io/yaml"

	"github.com/tym83/uncontained/deploy"
	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
	"github.com/tym83/uncontained/pkg/tunnel"
)

// AgentClusterRole is bound to every machine's ServiceAccount; the
// per-machine role adds its own Machine and Lease.
const AgentClusterRole = "uncontained:agent"

// Bootstrap installs the CRDs, the system namespace and the agent role.
func Bootstrap(ctx context.Context, cfg *rest.Config) error {
	ext, err := apiextensionsclient.NewForConfig(cfg)
	if err != nil {
		return err
	}
	files, err := fs.Glob(deploy.CRDs, "crds/*.yaml")
	if err != nil {
		return err
	}
	for _, f := range files {
		b, err := deploy.CRDs.ReadFile(f)
		if err != nil {
			return err
		}
		var crd apiextensionsv1.CustomResourceDefinition
		if err := yaml.UnmarshalStrict(b, &crd); err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
		cur, err := ext.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, crd.Name, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			_, err = ext.ApiextensionsV1().CustomResourceDefinitions().Create(ctx, &crd, metav1.CreateOptions{})
		case err == nil:
			crd.ResourceVersion = cur.ResourceVersion
			_, err = ext.ApiextensionsV1().CustomResourceDefinitions().Update(ctx, &crd, metav1.UpdateOptions{})
		}
		if err != nil {
			return fmt.Errorf("install %s: %w", crd.Name, err)
		}
		err = wait.PollUntilContextTimeout(ctx, 200*time.Millisecond, 30*time.Second, true, func(ctx context.Context) (bool, error) {
			c, err := ext.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, crd.Name, metav1.GetOptions{})
			if err != nil {
				return false, nil
			}
			for _, cond := range c.Status.Conditions {
				if cond.Type == apiextensionsv1.Established && cond.Status == apiextensionsv1.ConditionTrue {
					return true, nil
				}
			}
			return false, nil
		})
		if err != nil {
			return fmt.Errorf("%s not established: %w", crd.Name, err)
		}
		klog.InfoS("CRD installed", "name", crd.Name)
	}

	kc, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return err
	}
	// default and kube-system are created by kube-apiserver's system
	// namespaces controller, which the generic plane does not run; the
	// legacy token tracking controller still writes a ConfigMap to
	// kube-system.
	for _, ns := range []string{"default", "kube-system", api.SystemNamespace} {
		_, err = kc.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, metav1.CreateOptions{})
		if err != nil && !apierrors.IsAlreadyExists(err) {
			return err
		}
	}
	role := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: AgentClusterRole},
		Rules: []rbacv1.PolicyRule{
			{APIGroups: []string{api.Group}, Resources: []string{"runs"}, Verbs: []string{"get", "list", "watch"}},
			{APIGroups: []string{api.Group}, Resources: []string{"runs/status"}, Verbs: []string{"get", "update", "patch"}},
			{APIGroups: []string{api.Group}, Resources: []string{"machines"}, Verbs: []string{"get", "list", "watch"}},
			{APIGroups: []string{""}, Resources: []string{"configmaps"}, Verbs: []string{"get"}},
			// The reverse tunnel for exec, attach and port forwarding
			// (pkg/tunnel); the node provider admits a machine's tunnel
			// only from the identity that may write its status.
			{APIGroups: []string{tunnel.Group}, Resources: []string{"machines/proxy"}, Verbs: []string{"get"}},
		},
	}
	if err := applyClusterRole(ctx, kc, role); err != nil {
		return err
	}
	binding := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: AgentClusterRole},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: AgentClusterRole},
		Subjects:   []rbacv1.Subject{{APIGroup: "rbac.authorization.k8s.io", Kind: "Group", Name: "system:serviceaccounts:" + api.SystemNamespace}},
	}
	_, err = kc.RbacV1().ClusterRoleBindings().Create(ctx, binding, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return err
	}
	return nil
}

func applyClusterRole(ctx context.Context, kc kubernetes.Interface, role *rbacv1.ClusterRole) error {
	cur, err := kc.RbacV1().ClusterRoles().Get(ctx, role.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = kc.RbacV1().ClusterRoles().Create(ctx, role, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	role.ResourceVersion = cur.ResourceVersion
	_, err = kc.RbacV1().ClusterRoles().Update(ctx, role, metav1.UpdateOptions{})
	return err
}
