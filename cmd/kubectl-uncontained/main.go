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

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
	"github.com/tym83/uncontained/pkg/enroll"
	"github.com/tym83/uncontained/pkg/join"
	"github.com/tym83/uncontained/pkg/kube"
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
	dyn := dynamic.NewForConfigOrDie(cfg)
	ctx := context.Background()

	switch cmd {
	case "join":
		hc, err := rest.HTTPClientFor(cfg)
		check(err)
		tok, err := enroll.Machine(ctx, &kube.Client{Server: strings.TrimRight(cfg.Host, "/"), HTTP: hc},
			enroll.Options{Name: name, Expiration: *expiration, BindUser: *bindUser})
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
			code, err := join.QR(l.String())
			check(err)
			fmt.Print(code)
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
