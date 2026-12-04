// unc-node-provider makes the machines of an uncontained core Nodes of a
// container module's Pod API, virtual-kubelet style: Pods bound to them
// run as Runs of the uncontained agents (in a jail, a chroot or as plain
// processes, by the machine), and their logs, exec, attach and port
// forwarding are served through a kubelet API endpoint; exec, attach and
// port forwarding reach the machines through the reverse tunnels their
// agents open (pkg/tunnel). See docs/resource-delegation.md, "Two
// implementations of the Pod API" and "Exec, attach and port-forward".
package main

import (
	"context"
	"flag"
	"log"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/tym83/uncontained/pkg/agent"
	"github.com/tym83/uncontained/pkg/nodeprovider"
	"github.com/tym83/uncontained/pkg/tunnel"
)

func main() {
	var (
		kubeconfig = flag.String("kubeconfig", os.Getenv("KUBECONFIG"), "kubeconfig of the core (rights on nodes, pods, leases, runs, machines, configmaps, secrets, service account tokens)")
		nodeIP     = flag.String("node-ip", "", "address the module's kube-apiserver reaches the kubelet API on (default: the address of the default route)")
		port       = flag.Int("port", 10260, "kubelet API port")
		selector   = flag.String("machine-selector", "", "label selector of the Machines that become Nodes (default: every Machine not on linux that runs images)")
		cpu        = flag.String("cpu", "4", "CPU capacity of each Node")
		memory     = flag.String("memory", "8Gi", "memory capacity of each Node")
		maxPods    = flag.Int64("max-pods", 110, "pod capacity of each Node")
		certFile   = flag.String("tls-cert-file", "", "serving certificate of the kubelet API (default: self-signed)")
		keyFile    = flag.String("tls-private-key-file", "", "key of -tls-cert-file")
		clientCA   = flag.String("client-ca-file", "", "require client certificates signed by this CA on the kubelet API")
		interval   = flag.Duration("interval", 2*time.Second, "reconcile interval")
		streamCN   = flag.String("stream-clients", "kube-apiserver-kubelet-client", "comma-separated common names of client certificates allowed to exec, attach and forward ports")
		tunPort    = flag.Int("tunnel-port", 10261, "port of the endpoint the agents' tunnels reach through the core (0: no tunnels, no exec)")
		rhCA       = flag.String("requestheader-client-ca-file", "", "CA of the core's front-proxy client certificate (needed for tunnels)")
		rhNames    = flag.String("requestheader-allowed-names", "front-proxy-client", "comma-separated common names accepted from the front-proxy CA")
		tunSvc     = flag.String("tunnel-service", "uncontained-system/unc-node-provider", "<namespace>/<name> under which the core reaches the tunnel endpoint; the provider registers the APIService of "+tunnel.Group+" for it (empty: register nothing)")
		tunCA      = flag.String("tunnel-ca-file", "", "CA of -tls-cert-file for the APIService (default: the serving certificate itself)")
	)
	flag.Parse()
	log.SetFlags(log.LstdFlags | log.LUTC)
	cfg, err := clientcmd.BuildConfigFromFlags("", *kubeconfig)
	if err != nil {
		log.Fatal(err)
	}
	cfg.QPS, cfg.Burst = 50, 100
	cfg.UserAgent = "unc-node-provider/" + agent.Version
	kc, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		log.Fatal(err)
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		log.Fatal(err)
	}
	if *nodeIP == "" {
		*nodeIP = defaultIP()
	}
	o := nodeprovider.Options{NodeIP: *nodeIP, Port: *port, MaxPods: *maxPods, Version: agent.Version, Interval: *interval,
		CPU: resource.MustParse(*cpu), Memory: resource.MustParse(*memory)}
	if *selector != "" {
		s, err := labels.Parse(*selector)
		if err != nil {
			log.Fatalf("-machine-selector: %v", err)
		}
		o.MachineSelector = s
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	p := nodeprovider.New(kc, dyn, o)
	so := nodeprovider.ServerOptions{CertFile: *certFile, KeyFile: *keyFile, ClientCAFile: *clientCA,
		StreamClients: split(*streamCN)}
	to := nodeprovider.TunnelOptions{Port: *tunPort, RequestHeaderCAFile: *rhCA, AllowedNames: split(*rhNames),
		Service: *tunSvc, CAFile: *tunCA}
	if ns, name, ok := strings.Cut(*tunSvc, "/"); ok {
		so.DNSNames = []string{name + "." + ns + ".svc"}
	}
	go func() {
		if err := p.Serve(ctx, so); err != nil {
			log.Fatalf("kubelet API: %v", err)
		}
	}()
	if *tunPort != 0 {
		go func() {
			if err := p.ServeTunnels(ctx, so, to); err != nil {
				log.Fatalf("tunnels: %v", err)
			}
		}()
	}
	log.Printf("unc-node-provider %s: nodes at %s:%d", agent.Version, *nodeIP, *port)
	if err := p.Run(ctx); err != nil && ctx.Err() == nil {
		log.Fatal(err)
	}
}

func split(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// defaultIP is the source address of the default route.
func defaultIP() string {
	c, err := net.Dial("udp", "1.1.1.1:53")
	if err != nil {
		return "127.0.0.1"
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP.String()
}
