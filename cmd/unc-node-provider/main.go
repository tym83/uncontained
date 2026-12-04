// unc-node-provider makes the machines of an uncontained core Nodes of a
// container module's Pod API, virtual-kubelet style: Pods bound to them
// run as Runs of the uncontained agents (in a jail, a chroot or as plain
// processes, by the machine), and their logs are served through a kubelet
// API endpoint. See docs/resource-delegation.md, "Two implementations of
// the Pod API".
package main

import (
	"context"
	"flag"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/tym83/uncontained/pkg/agent"
	"github.com/tym83/uncontained/pkg/nodeprovider"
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
	go func() {
		if err := p.Serve(ctx, nodeprovider.ServerOptions{CertFile: *certFile, KeyFile: *keyFile, ClientCAFile: *clientCA}); err != nil {
			log.Fatalf("kubelet API: %v", err)
		}
	}()
	log.Printf("unc-node-provider %s: nodes at %s:%d", agent.Version, *nodeIP, *port)
	if err := p.Run(ctx); err != nil && ctx.Err() == nil {
		log.Fatal(err)
	}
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
