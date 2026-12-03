// kubectl-uncontained is a kubectl plugin for uncontained control planes:
//
//	kubectl uncontained join <machine> [--server URL] [--qr]   per-machine token and join link
//	kubectl uncontained move <run> --to <machine> [-n ns]      move a Run to another machine
//	kubectl uncontained output <run> [-n ns]                   the last lines a Run printed
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	"rsc.io/qr"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
	"github.com/tym83/uncontained/pkg/join"
)

var (
	machinesGVR = schema.GroupVersionResource{Group: api.Group, Version: api.Version, Resource: "machines"}
	runsGVR     = schema.GroupVersionResource{Group: api.Group, Version: api.Version, Resource: "runs"}
)

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  kubectl uncontained join <machine> [--server URL] [--no-ca] [--qr] [--token-only] [--expiration 8760h]
  kubectl uncontained move <run> --to <machine> [-n namespace]
  kubectl uncontained output <run> [-n namespace]`)
	os.Exit(2)
}

func main() {
	if len(os.Args) < 3 {
		usage()
	}
	cmd, name := os.Args[1], strings.TrimPrefix(strings.TrimPrefix(os.Args[2], "run/"), "machine/")
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	kubeconfig := fs.String("kubeconfig", "", "kubeconfig (default: $KUBECONFIG or ~/.kube/config)")
	kctx := fs.String("context", "", "kubeconfig context")
	ns := fs.String("n", "default", "namespace of the Run")
	to := fs.String("to", "", "machine to move the Run to")
	server := fs.String("server", "", "API URL the machine will use (default: the kubeconfig's)")
	noCA := fs.Bool("no-ca", false, "leave the CA out of the link: the server has a publicly trusted certificate")
	showQR := fs.Bool("qr", false, "also print the join link as a QR code")
	tokenOnly := fs.Bool("token-only", false, "print only the token")
	expiration := fs.Duration("expiration", 365*24*time.Hour, "token lifetime")
	bindUser := fs.String("bind-user", "", "also grant the machine's rules to this user (e.g. an OIDC identity of a CI job)")
	_ = fs.Parse(os.Args[3:])

	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if *kubeconfig != "" {
		rules.ExplicitPath = *kubeconfig
	}
	cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: *kctx})
	cfg, err := cc.ClientConfig()
	check(err)
	kc := kubernetes.NewForConfigOrDie(cfg)
	dyn := dynamic.NewForConfigOrDie(cfg)
	ctx := context.Background()

	switch cmd {
	case "join":
		tok, err := joinMachine(ctx, kc, dyn, name, *expiration, *bindUser)
		check(err)
		if *tokenOnly {
			fmt.Println(tok)
			return
		}
		l := join.Link{Server: cfg.Host, Token: tok, Name: name}
		if *server != "" {
			l.Server = *server
		}
		if !*noCA {
			l.CA = cfg.CAData
			if len(l.CA) == 0 && cfg.CAFile != "" {
				l.CA, err = os.ReadFile(cfg.CAFile)
				check(err)
			}
		}
		fmt.Println(l.String())
		if *showQR {
			printQR(l.String())
		}
	case "move":
		if *to == "" {
			usage()
		}
		_, err := dyn.Resource(machinesGVR).Get(ctx, *to, metav1.GetOptions{})
		check(err)
		patch, _ := json.Marshal(map[string]any{"spec": map[string]any{"machineName": *to}})
		_, err = dyn.Resource(runsGVR).Namespace(*ns).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{})
		check(err)
		fmt.Printf("run/%s moving to %s\n", name, *to)
	case "output":
		u, err := dyn.Resource(runsGVR).Namespace(*ns).Get(ctx, name, metav1.GetOptions{})
		check(err)
		lines, _, _ := unstructured.NestedStringSlice(u.Object, "status", "output")
		for _, l := range lines {
			fmt.Println(l)
		}
	default:
		usage()
	}
}

// joinMachine creates the machine's ServiceAccount, its Machine and Lease,
// rules that let it change only those two, and returns a token for it.
func joinMachine(ctx context.Context, kc kubernetes.Interface, dyn dynamic.Interface, name string, exp time.Duration, user string) (string, error) {
	sa := "machine-" + name
	ns := api.SystemNamespace
	ignore := func(err error) error {
		if apierrors.IsAlreadyExists(err) {
			return nil
		}
		return err
	}
	if _, err := kc.CoreV1().ServiceAccounts(ns).Create(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: sa}}, metav1.CreateOptions{}); ignore(err) != nil {
		return "", err
	}
	m := &unstructured.Unstructured{Object: map[string]any{"apiVersion": api.APIVersion, "kind": "Machine", "metadata": map[string]any{"name": name}}}
	if _, err := dyn.Resource(machinesGVR).Create(ctx, m, metav1.CreateOptions{}); ignore(err) != nil {
		return "", err
	}
	if _, err := kc.CoordinationV1().Leases(ns).Create(ctx, &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: name}}, metav1.CreateOptions{}); ignore(err) != nil {
		return "", err
	}
	role := "uncontained:machine:" + name
	subj := []rbacv1.Subject{{Kind: "ServiceAccount", Name: sa, Namespace: ns}}
	if user != "" {
		subj = append(subj, rbacv1.Subject{APIGroup: "rbac.authorization.k8s.io", Kind: "User", Name: user})
		// Shared rules for every agent, which ServiceAccounts get by group.
		b := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "uncontained:agent:" + strings.ReplaceAll(user, "/", "-")},
			Subjects: []rbacv1.Subject{{APIGroup: "rbac.authorization.k8s.io", Kind: "User", Name: user}},
			RoleRef:  rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "uncontained:agent"}}
		if _, err := kc.RbacV1().ClusterRoleBindings().Create(ctx, b, metav1.CreateOptions{}); ignore(err) != nil {
			return "", err
		}
	}
	cr := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: role}, Rules: []rbacv1.PolicyRule{
		{APIGroups: []string{api.Group}, Resources: []string{"machines", "machines/status"}, ResourceNames: []string{name}, Verbs: []string{"get", "update", "patch"}},
	}}
	if _, err := kc.RbacV1().ClusterRoles().Create(ctx, cr, metav1.CreateOptions{}); ignore(err) != nil {
		return "", err
	}
	crb := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: role}, Subjects: subj,
		RoleRef: rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: role}}
	if _, err := kc.RbacV1().ClusterRoleBindings().Create(ctx, crb, metav1.CreateOptions{}); ignore(err) != nil {
		return "", err
	}
	r := &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Name: role, Namespace: ns}, Rules: []rbacv1.PolicyRule{
		{APIGroups: []string{"coordination.k8s.io"}, Resources: []string{"leases"}, ResourceNames: []string{name}, Verbs: []string{"get", "update", "patch"}},
	}}
	if _, err := kc.RbacV1().Roles(ns).Create(ctx, r, metav1.CreateOptions{}); ignore(err) != nil {
		return "", err
	}
	rb := &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: role, Namespace: ns}, Subjects: subj,
		RoleRef: rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "Role", Name: role}}
	if _, err := kc.RbacV1().RoleBindings(ns).Create(ctx, rb, metav1.CreateOptions{}); ignore(err) != nil {
		return "", err
	}
	secs := int64(exp.Seconds())
	tr, err := kc.CoreV1().ServiceAccounts(ns).CreateToken(ctx, sa, &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{ExpirationSeconds: &secs}}, metav1.CreateOptions{})
	if err != nil {
		return "", fmt.Errorf("token request: %w", err)
	}
	return tr.Status.Token, nil
}

// printQR draws the code with half blocks, two modules per character row.
func printQR(s string) {
	code, err := qr.Encode(s, qr.L)
	check(err)
	n := code.Size
	at := func(x, y int) bool { return x >= 0 && y >= 0 && x < n && y < n && code.Black(x, y) }
	for y := -2; y < n+2; y += 2 {
		var b strings.Builder
		for x := -2; x < n+2; x++ {
			top, bot := at(x, y), at(x, y+1)
			switch {
			case top && bot:
				b.WriteString(" ")
			case top:
				b.WriteString("▄")
			case bot:
				b.WriteString("▀")
			default:
				b.WriteString("█")
			}
		}
		fmt.Println(b.String())
	}
}

func check(err error) {
	if err != nil {
		var se *apierrors.StatusError
		if errors.As(err, &se) {
			fmt.Fprintln(os.Stderr, "error:", se.ErrStatus.Message)
		} else {
			fmt.Fprintln(os.Stderr, "error:", err)
		}
		os.Exit(1)
	}
}
