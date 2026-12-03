// uncontained-apiserver is the generic control plane of KEP-4080 (the
// sample in k8s.io/kubernetes/pkg/controlplane/apiserver/samples/generic):
// a Kubernetes API server without Pods, Nodes or Services. On top of the
// sample it can start an embedded etcd and create its own certificates and
// tokens, so that one binary is the whole control plane, and it runs the
// garbage collector, the namespace controller and the uncontained
// controller in-process.
package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	utilerrors "k8s.io/apimachinery/pkg/util/errors"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	genericapiserver "k8s.io/apiserver/pkg/server"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/client-go/rest"
	"k8s.io/component-base/cli"
	cliflag "k8s.io/component-base/cli/flag"
	"k8s.io/component-base/cli/globalflag"
	"k8s.io/component-base/logs"
	logsapi "k8s.io/component-base/logs/api/v1"
	_ "k8s.io/component-base/logs/json/register"
	_ "k8s.io/component-base/metrics/prometheus/clientgo"
	_ "k8s.io/component-base/metrics/prometheus/version"
	"k8s.io/component-base/term"
	"k8s.io/component-base/version"
	"k8s.io/component-base/version/verflag"
	"k8s.io/klog/v2"
	"k8s.io/kubernetes/pkg/controlplane/apiserver/samples/generic/server"

	uapiserver "github.com/tym83/uncontained/internal/apiserver"
	"github.com/tym83/uncontained/internal/controller"
	"github.com/tym83/uncontained/pkg/chain"
	// Resource-level delegation of container resources to a removable
	// module (docs/resource-delegation.md).
	"github.com/tym83/uncontained/pkg/delegation"
)

func init() {
	utilruntime.Must(logsapi.AddFeatureGates(utilfeature.DefaultMutableFeatureGate))
}

type ours struct {
	dataDir, etcdDir string
	etcdPort         int
	sans             []string
	controllers      bool
	grace            time.Duration
}

func ourFlags(o *ours) *pflag.FlagSet {
	fs := pflag.NewFlagSet("uncontained", pflag.ContinueOnError)
	fs.StringVar(&o.dataDir, "data-dir", "", "create (once) and use certificates, a service account key, an admin token and admin.kubeconfig in this directory")
	fs.StringVar(&o.etcdDir, "embedded-etcd-dir", "", "start an embedded single-member etcd with its data in this directory and use it")
	fs.IntVar(&o.etcdPort, "embedded-etcd-port", 2379, "client port of the embedded etcd on 127.0.0.1 (the peer port is one above)")
	fs.StringSliceVar(&o.sans, "tls-san", nil, "extra DNS names and IPs for the serving certificate made in --data-dir")
	fs.BoolVar(&o.controllers, "run-controllers", true, "install the uncontained CRDs and run the uncontained, garbage collector and namespace controllers in-process")
	fs.DurationVar(&o.grace, "machine-grace", 0, "extra time after a machine's lease expires before it is marked NotReady")
	return fs
}

// preScan reads our flags (and --secure-port) from args without failing on
// the many flags of the sample server.
func preScan(args []string) (ours, int) {
	var o ours
	fs := ourFlags(&o)
	port := 6443
	fs.IntVar(&port, "secure-port", 6443, "")
	fs.ParseErrorsAllowlist.UnknownFlags = true
	fs.Usage = func() {}
	_ = fs.Parse(args)
	return o, port
}

func has(args []string, flag string) bool {
	for _, a := range args {
		if a == "--"+flag || strings.HasPrefix(a, "--"+flag+"=") {
			return true
		}
	}
	return false
}

func main() {
	args := os.Args[1:]
	o, port := preScan(args)
	var defaults []string
	add := func(flag, value string) {
		if !has(args, flag) {
			defaults = append(defaults, "--"+flag+"="+value)
		}
	}
	var files uapiserver.Files
	if o.dataDir != "" {
		var err error
		if files, err = uapiserver.Ensure(o.dataDir, o.sans, port); err != nil {
			fmt.Fprintln(os.Stderr, "data dir:", err)
			os.Exit(1)
		}
		add("tls-cert-file", files.ServingCert)
		add("tls-private-key-file", files.ServingKey)
		add("service-account-issuer", "https://uncontained.local")
		add("service-account-key-file", files.SAPub)
		add("service-account-signing-key-file", files.SAKey)
		add("token-auth-file", files.Tokens)
		add("authorization-mode", "RBAC")
		add("cert-dir", filepath.Join(o.dataDir, "certs"))
	}
	if o.etcdDir != "" {
		add("etcd-servers", "http://127.0.0.1:"+strconv.Itoa(o.etcdPort))
	}
	cmd := newCommand(o, files)
	cmd.SetArgs(append(defaults, args...))
	os.Exit(cli.Run(cmd))
}

func newCommand(o ours, files uapiserver.Files) *cobra.Command {
	s := server.NewOptions()
	// Tokens bound to pods and nodes of a container module validate
	// against the module (pkg/delegation); without one, as before.
	s.Authentication.ServiceAccounts.OptionalTokenGetter = delegation.TokenGetter(s.Authentication.ServiceAccounts.OptionalTokenGetter)
	cmd := &cobra.Command{
		Use: "uncontained-apiserver",
		Long: `uncontained-apiserver serves the Kubernetes API without the container
domain: no Pods, Nodes or Services. It is the generic control plane sample of
KEP-4080 with an optional embedded etcd, self-made certificates and the
uncontained controllers built in.`,
		SilenceUsage: true,
		PersistentPreRunE: func(*cobra.Command, []string) error {
			rest.SetDefaultWarningHandler(rest.NoWarnings{})
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			verflag.PrintAndExitIfRequested()
			if err := logsapi.ValidateAndApply(s.Logs, utilfeature.DefaultFeatureGate); err != nil {
				return err
			}
			cliflag.PrintFlags(cmd.Flags())
			ctx := genericapiserver.SetupSignalContext()
			if o.etcdDir != "" {
				url, stop, err := uapiserver.StartEtcd(o.etcdDir, o.etcdPort, o.etcdPort+1)
				if err != nil {
					return fmt.Errorf("embedded etcd: %w", err)
				}
				defer stop()
				klog.InfoS("embedded etcd ready", "url", url, "dir", o.etcdDir)
			}
			completed, err := s.Complete(ctx, []string{}, []net.IP{})
			if err != nil {
				return err
			}
			if errs := completed.Validate(); len(errs) != 0 {
				return utilerrors.NewAggregate(errs)
			}
			utilfeature.DefaultMutableFeatureGate.AddMetrics()
			return run(ctx, o, files, completed)
		},
	}
	var nfs cliflag.NamedFlagSets
	s.AddFlags(&nfs)
	verflag.AddFlags(nfs.FlagSet("global"))
	globalflag.AddGlobalFlags(nfs.FlagSet("global"), cmd.Name(), logs.SkipLoggingConfigurationFlags())
	var tmp ours
	nfs.FlagSet("uncontained").AddFlagSet(ourFlags(&tmp))
	fs := cmd.Flags()
	for _, f := range nfs.FlagSets {
		fs.AddFlagSet(f)
	}
	cols, _, _ := term.TerminalSize(cmd.OutOrStdout())
	cliflag.SetUsageAndHelpFunc(cmd, nfs, cols)
	return cmd
}

func run(ctx context.Context, o ours, files uapiserver.Files, opts serverOptions) error {
	klog.Infof("Version: %+v", version.Get())
	config, err := server.NewConfig(opts)
	if err != nil {
		return err
	}
	// The aggregator is the outermost server: its chain sees every request.
	// Registered wrappers go inside it, after authentication and
	// authorization (see pkg/chain and docs/interfaces.md).
	if chain.Len() > 0 {
		config.Aggregator.GenericConfig.BuildHandlerChainFunc = func(h http.Handler, c *genericapiserver.Config) http.Handler {
			return genericapiserver.DefaultBuildHandlerChain(chain.Wrap(h), c)
		}
	}
	completed, err := config.Complete()
	if err != nil {
		return err
	}
	srv, err := server.CreateServerChain(completed)
	if err != nil {
		return err
	}
	srv.GenericAPIServer.AddPostStartHookOrDie("uncontained-chain-start", func(hc genericapiserver.PostStartHookContext) error {
		return chain.Started(ctx, chain.Start{
			Loopback:        rest.CopyConfig(hc.LoopbackClientConfig),
			ProxyClientCert: opts.ProxyClientCertFile,
			ProxyClientKey:  opts.ProxyClientKeyFile,

			ServiceAccountIssuer:         firstIssuer(opts),
			ServiceAccountSigningKeyFile: opts.ServiceAccountSigningKeyFile,
			APIAudiences:                 apiAudiences(opts),
		})
	})
	if o.controllers {
		srv.GenericAPIServer.AddPostStartHookOrDie("uncontained-controllers", func(hc genericapiserver.PostStartHookContext) error {
			cfg := rest.CopyConfig(hc.LoopbackClientConfig)
			go func() {
				for {
					if err := controller.Bootstrap(ctx, cfg); err != nil {
						klog.ErrorS(err, "bootstrap, retrying")
						select {
						case <-ctx.Done():
							return
						case <-time.After(2 * time.Second):
							continue
						}
					}
					break
				}
				go func() {
					if err := controller.RunKubeControllers(ctx, cfg); err != nil {
						klog.ErrorS(err, "garbage collector and namespace controller")
					}
				}()
				if err := controller.Run(ctx, cfg, controller.Options{Grace: o.grace}); err != nil {
					klog.ErrorS(err, "uncontained controller")
				}
			}()
			return nil
		})
	}
	if files.AdminKubeconfig != "" {
		klog.InfoS("admin kubeconfig", "path", files.AdminKubeconfig)
	}
	prepared, err := srv.PrepareRun()
	if err != nil {
		return err
	}
	return prepared.Run(ctx)
}

func firstIssuer(opts serverOptions) string {
	if a := opts.Authentication; a != nil && a.ServiceAccounts != nil && len(a.ServiceAccounts.Issuers) > 0 {
		return a.ServiceAccounts.Issuers[0]
	}
	return ""
}

func apiAudiences(opts serverOptions) []string {
	if a := opts.Authentication; a != nil {
		if len(a.APIAudiences) > 0 {
			return a.APIAudiences
		}
		if a.ServiceAccounts != nil {
			return a.ServiceAccounts.Issuers
		}
	}
	return nil
}
