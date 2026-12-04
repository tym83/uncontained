// uncontained-agent makes this machine a member of an uncontained control
// plane and runs the Runs assigned to it as OS processes or wasm modules.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"time"

	"github.com/tym83/uncontained/pkg/agent"
	"github.com/tym83/uncontained/pkg/join"
	"github.com/tym83/uncontained/pkg/kube"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "adb" {
		os.Exit(adbMain(os.Args[2:]))
	}
	// Inside an illumos zone, zlogin runs the agent binary to enter a
	// container's filesystem (pkg/agent/zone_illumos.go).
	if len(os.Args) > 2 && os.Args[1] == "zone-exec" {
		log.Fatal(agent.ZoneExec(os.Args[2]))
	}
	if len(os.Args) > 3 && os.Args[1] == "zone-enter" {
		log.Fatal(agent.ZoneEnter(os.Args[2], os.Args[3:]))
	}
	var (
		server      = flag.String("server", "", "API server URL, e.g. https://cp.example.com:6443")
		token       = flag.String("token", "", "bearer token")
		tokenFile   = flag.String("token-file", "", "file with the bearer token")
		caFile      = flag.String("ca-file", "", "PEM file with the CA to trust (default: system roots)")
		insecure    = flag.Bool("insecure-skip-tls-verify", false, "do not verify the server certificate (testing only)")
		joinLink    = flag.String("join", "", "uncontained://join link with server, token, CA and name (visible in the process list: prefer -join-file or $UNC_JOIN)")
		joinFile    = flag.String("join-file", "", "file with the uncontained://join link")
		name        = flag.String("name", "", "Machine name (default: host name)")
		labels      = flag.String("labels", "", "extra Machine labels, k=v,k2=v2")
		heartbeat   = flag.Duration("heartbeat", 10*time.Second, "heartbeat interval")
		lease       = flag.Duration("lease-duration", 40*time.Second, "how long the machine stays Ready without a heartbeat")
		stateDir    = flag.String("state-dir", "", "directory for the wasm cache and run state")
		statusFile  = flag.String("status-file", "", "write a JSON status summary here after every heartbeat")
		noExec      = flag.Bool("disable-exec", false, "do not offer the exec capability")
		noTunnel    = flag.Bool("disable-tunnel", false, "do not open the tunnel for kubectl exec, attach and port-forward")
		insecureReg = flag.String("insecure-registry", "", "comma-separated registries reached over plain HTTP")
		regTokens   = flag.String("registry-token-file", "", `bearer tokens for registries, lines "<registry> <token>" or one token for all`)
		resync      = flag.Duration("resync", 20*time.Second, "list the machine's Runs this often besides watching them")
		noZones     = flag.Bool("disable-zones", false, "illumos: run images chrooted instead of in zones")
		podCIDR     = flag.String("pod-cidr", "", "illumos: subnet of the zones' own addresses (default 10.250.0.0/24)")
		version     = flag.Bool("version", false, "print the version and exit")
		chromeVer   = flag.String("android-chrome-version", "", "Android: Chrome's major version from PackageManager (empty: not installed)")
		adbKeyDir   = flag.String("adb-key-dir", "", "Android: directory with the key paired with Wireless debugging")
		adbPortFile = flag.String("adb-port-file", "", "Android: file with the current Wireless debugging port")
	)
	flag.Parse()
	agent.AndroidChrome.Version, agent.AndroidChrome.ADBKeyDir, agent.AndroidChrome.ADBPortFile = *chromeVer, *adbKeyDir, *adbPortFile
	agent.RegistryTokenFile = *regTokens
	if *insecureReg != "" {
		agent.InsecureRegistries = strings.Split(*insecureReg, ",")
	}
	agent.DisableZones = *noZones
	if *podCIDR != "" {
		agent.ZonePodCIDR = *podCIDR
	}
	if *version {
		fmt.Printf("uncontained-agent %s %s/%s\n", agent.Version, runtime.GOOS, runtime.GOARCH)
		return
	}
	log.SetFlags(log.LstdFlags | log.LUTC)
	cfg, err := kube.LoadConfig(*server, *token, *tokenFile, *caFile, *insecure)
	if err != nil {
		log.Fatal(err)
	}
	link, err := joinLinkFrom(*joinLink, *joinFile)
	if err != nil {
		log.Fatalf("join link: %v", err)
	}
	if link != "" {
		l, err := join.Parse(link)
		if err != nil {
			log.Fatalf("join link: %v", err)
		}
		cfg.Server, cfg.Token = l.Server, l.Token
		if len(l.CA) > 0 {
			cfg.CAData = l.CA
		}
		if *name == "" {
			*name = l.Name
		}
	}
	if cfg.Server == "" || cfg.Token == "" {
		log.Fatal("need -server and -token (or -token-file), or -join-file (or -join, or $UNC_JOIN)")
	}
	c, err := kube.New(cfg)
	if err != nil {
		log.Fatal(err)
	}
	extra := map[string]string{}
	for _, kv := range strings.Split(*labels, ",") {
		if k, v, ok := strings.Cut(kv, "="); ok {
			extra[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	a := agent.New(c, agent.Options{
		Name: *name, Labels: extra, Heartbeat: *heartbeat, LeaseDuration: *lease,
		StateDir: *stateDir, StatusFile: *statusFile, DisableExec: *noExec, DisableTunnel: *noTunnel, Resync: *resync,
	})
	// On SIGTERM too (a service manager, kill(1)) the agent stops its Runs
	// before it exits, so that no process outlives it.
	ctx, stop := signal.NotifyContext(context.Background(), stopSignals...)
	defer stop()
	log.Printf("uncontained-agent %s on %s/%s, machine %s, server %s", agent.Version, runtime.GOOS, runtime.GOARCH, a.Name(), cfg.Server)
	if err := a.Run(ctx); err != nil && ctx.Err() == nil {
		log.Fatal(err)
	}
}

// joinLinkFrom returns the join link from -join, -join-file or $UNC_JOIN,
// in that order. A link carries a token, so the file and the environment
// keep it out of the process list; the variable is cleared so that
// processes the agent starts do not inherit it.
func joinLinkFrom(flagValue, file string) (string, error) {
	if flagValue != "" {
		return flagValue, nil
	}
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(b)), nil
	}
	v := os.Getenv("UNC_JOIN")
	_ = os.Unsetenv("UNC_JOIN")
	return strings.TrimSpace(v), nil
}
