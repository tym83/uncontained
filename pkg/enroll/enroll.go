// Package enroll makes a machine known to a control plane: it creates the
// machine's ServiceAccount, its Machine and Lease and the RBAC that lets it
// change only those two, and requests a token for it. It uses pkg/kube, so
// the kubectl plugin, the gateway and a web page share it.
package enroll

import (
	"context"
	"fmt"
	"strings"
	"time"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
	"github.com/tym83/uncontained/pkg/kube"
)

// Options of Machine.
type Options struct {
	Name string
	// Expiration is the lifetime of the token.
	Expiration time.Duration
	// BindUser also gets the machine's rules, e.g. an OIDC identity of a CI
	// job. Optional.
	BindUser string
}

const (
	rbacGroup = "rbac.authorization.k8s.io"
	rbacPath  = "/apis/" + rbacGroup + "/v1"
	systemNS  = "/namespaces/" + api.SystemNamespace
)

type object = map[string]any

// Machine enrolls a machine and returns its token. What exists already is
// left as it is, so a second call only makes another token.
func Machine(ctx context.Context, c *kube.Client, o Options) (string, error) {
	sa, role := "machine-"+o.Name, "uncontained:machine:"+o.Name
	subjects := []object{{"kind": "ServiceAccount", "name": sa, "namespace": api.SystemNamespace}}
	var user []step
	if o.BindUser != "" {
		subject := object{"apiGroup": rbacGroup, "kind": "User", "name": o.BindUser}
		subjects = append(subjects, subject)
		// Shared rules for every agent, which ServiceAccounts get by group.
		user = []step{{rbacPath + "/clusterrolebindings", binding("ClusterRoleBinding", "ClusterRole",
			"uncontained:agent:"+strings.ReplaceAll(o.BindUser, "/", "-"), "uncontained:agent", []object{subject})}}
	}
	verbs := []string{"get", "update", "patch"}
	steps := append([]step{
		{"/api/v1" + systemNS + "/serviceaccounts", object{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": object{"name": sa}}},
		{"/apis/" + api.APIVersion + "/machines", object{"apiVersion": api.APIVersion, "kind": "Machine", "metadata": object{"name": o.Name}}},
		{"/apis/coordination.k8s.io/v1" + systemNS + "/leases", object{"apiVersion": "coordination.k8s.io/v1", "kind": "Lease", "metadata": object{"name": o.Name}}},
		{rbacPath + "/clusterroles", object{"apiVersion": rbacGroup + "/v1", "kind": "ClusterRole", "metadata": object{"name": role}, "rules": []object{
			{"apiGroups": []string{api.Group}, "resources": []string{"machines", "machines/status"}, "resourceNames": []string{o.Name}, "verbs": verbs},
		}}},
		{rbacPath + "/clusterrolebindings", binding("ClusterRoleBinding", "ClusterRole", role, role, subjects)},
		{rbacPath + systemNS + "/roles", object{"apiVersion": rbacGroup + "/v1", "kind": "Role", "metadata": object{"name": role}, "rules": []object{
			{"apiGroups": []string{"coordination.k8s.io"}, "resources": []string{"leases"}, "resourceNames": []string{o.Name}, "verbs": verbs},
		}}},
		{rbacPath + systemNS + "/rolebindings", binding("RoleBinding", "Role", role, role, subjects)},
	}, user...)
	for _, s := range steps {
		if err := c.Create(ctx, s.path, s.object, nil); err != nil && !kube.IsAlreadyExists(err) {
			return "", fmt.Errorf("create the %v of the machine: %w", s.object["kind"], err)
		}
	}
	request := object{"apiVersion": "authentication.k8s.io/v1", "kind": "TokenRequest", "spec": object{"expirationSeconds": int64(o.Expiration.Seconds())}}
	var answer struct {
		Status struct {
			Token string `json:"token"`
		} `json:"status"`
	}
	if err := c.Create(ctx, "/api/v1"+systemNS+"/serviceaccounts/"+sa+"/token", request, &answer); err != nil {
		return "", fmt.Errorf("token request: %w", err)
	}
	return answer.Status.Token, nil
}

type step struct {
	path   string
	object object
}

func binding(kind, roleKind, name, role string, subjects []object) object {
	return object{"apiVersion": rbacGroup + "/v1", "kind": kind, "metadata": object{"name": name},
		"roleRef": object{"apiGroup": rbacGroup, "kind": roleKind, "name": role}, "subjects": subjects}
}
