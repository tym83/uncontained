// Package agent turns a machine into a member of an uncontained control
// plane: it registers a Machine, renews its Lease, watches the Runs
// assigned to it and runs them as OS processes or WebAssembly modules.
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
	"github.com/tym83/uncontained/pkg/kube"
)

// Version is set at build time.
var Version = "dev"

// Options configure an Agent.
type Options struct {
	Name      string
	Labels    map[string]string
	Heartbeat time.Duration
	// LeaseDuration tells the controller how long to wait before it
	// declares the machine NotReady.
	LeaseDuration time.Duration
	// StateDir keeps the wasm cache and per-run state directories.
	StateDir string
	// StatusFile, when set, receives a JSON summary after every heartbeat
	// (the Android app's status screen reads it).
	StatusFile string
	// DisableExec turns the exec capability off (e.g. in a browser), and
	// with it `kubectl exec`.
	DisableExec bool
	// DisableTunnel keeps the agent from opening the reverse tunnel that
	// carries exec, attach and port forwarding (pkg/tunnel).
	DisableTunnel bool
	// Resync lists the machine's Runs again this often, besides the watch:
	// some proxies in front of the API (a tunnel, a mobile carrier) buffer
	// a streamed watch response, so its events arrive late or not at all.
	Resync time.Duration
	Logf   func(format string, args ...any)
}

// podCIDRHook returns the subnet the machine gives isolated instances
// with their own network stack (illumos zones), if any.
var podCIDRHook func() string

// Agent is one machine's agent.
type Agent struct {
	c    *kube.Client
	o    Options
	info SysInfo

	mu      sync.Mutex
	running map[string]*supervisor // key: namespace/name
	lastRTT time.Duration
	lastOK  time.Time
	lastErr string
}

func New(c *kube.Client, o Options) *Agent {
	if o.Heartbeat == 0 {
		o.Heartbeat = 10 * time.Second
	}
	if o.LeaseDuration == 0 {
		o.LeaseDuration = 40 * time.Second
	}
	if o.Resync == 0 {
		o.Resync = 20 * time.Second
	}
	if o.Logf == nil {
		o.Logf = log.Printf
	}
	info := Info()
	if o.Name == "" {
		o.Name = SanitizeName(info.Hostname)
	}
	if o.StateDir == "" {
		o.StateDir = defaultStateDir()
	}
	c.UserAgent = fmt.Sprintf("uncontained-agent/%s (%s/%s)", Version, runtime.GOOS, runtime.GOARCH)
	return &Agent{c: c, o: o, info: info, running: map[string]*supervisor{}}
}

// Name returns the Machine name.
func (a *Agent) Name() string { return a.o.Name }

// Capabilities lists what this agent can run.
func (a *Agent) Capabilities() []string {
	var caps []string
	for _, d := range drivers {
		caps = append(caps, d.Capabilities(a)...)
	}
	caps = append(caps, a.info.Apps...)
	return caps
}

// Run registers the machine and serves until ctx is done.
func (a *Agent) Run(ctx context.Context) error {
	b := kube.Backoff{Min: time.Second, Max: 30 * time.Second}
	for {
		err := a.register(ctx)
		if err == nil {
			break
		}
		a.o.Logf("register: %v", err)
		if !kube.Sleep(ctx, b.Next()) {
			return ctx.Err()
		}
	}
	a.o.Logf("machine %s registered: %s/%s %s, capabilities %v", a.o.Name, a.info.OS, a.info.Arch, a.info.OSVersion, a.Capabilities())
	go a.heartbeatLoop(ctx)
	go a.resyncLoop(ctx)
	if !a.o.DisableTunnel {
		go a.tunnelLoop(ctx)
	}
	a.watchRuns(ctx)
	a.stopAll()
	return ctx.Err()
}

func machinePath(name string) string {
	return "/apis/uncontained.dev/v1alpha1/machines/" + name
}

func (a *Agent) labels() map[string]string {
	l := map[string]string{
		api.LabelOS:       a.info.OS,
		api.LabelArch:     a.info.Arch,
		api.LabelHostname: SanitizeLabel(a.info.Hostname),
	}
	for k, v := range a.o.Labels {
		l[k] = v
	}
	return l
}

func (a *Agent) register(ctx context.Context) error {
	var m api.Machine
	err := a.c.Get(ctx, machinePath(a.o.Name), &m)
	if kube.IsNotFound(err) {
		m = api.Machine{
			TypeMeta:   api.TypeMeta{APIVersion: api.APIVersion, Kind: "Machine"},
			ObjectMeta: api.ObjectMeta{Name: a.o.Name, Labels: a.labels()},
		}
		err = a.c.Create(ctx, "/apis/uncontained.dev/v1alpha1/machines", m, &m)
		if kube.IsAlreadyExists(err) {
			err = nil
		}
	}
	if err != nil {
		return err
	}
	if err := a.label(ctx); err != nil {
		return err
	}
	return a.heartbeat(ctx)
}

func (a *Agent) label(ctx context.Context) error {
	if err := a.c.MergePatch(ctx, machinePath(a.o.Name), map[string]any{"metadata": map[string]any{"labels": a.labels()}}, nil); err != nil {
		return fmt.Errorf("label the machine: %w", err)
	}
	return nil
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }

func (a *Agent) heartbeat(ctx context.Context) error {
	start := time.Now()
	leasePath := "/apis/coordination.k8s.io/v1/namespaces/" + api.SystemNamespace + "/leases/" + a.o.Name
	renew := time.Now().UTC().Format("2006-01-02T15:04:05.000000Z07:00")
	spec := map[string]any{
		"holderIdentity":       a.o.Name,
		"leaseDurationSeconds": int(a.o.LeaseDuration.Seconds()),
		"renewTime":            renew,
	}
	err := a.c.MergePatch(ctx, leasePath, map[string]any{"spec": spec}, nil)
	if kube.IsNotFound(err) {
		err = a.c.Create(ctx, "/apis/coordination.k8s.io/v1/namespaces/"+api.SystemNamespace+"/leases", map[string]any{
			"apiVersion": "coordination.k8s.io/v1", "kind": "Lease",
			"metadata": map[string]any{"name": a.o.Name, "namespace": api.SystemNamespace},
			"spec":     spec,
		}, nil)
	}
	if err != nil {
		a.setErr(err)
		return err
	}
	rtt := time.Since(start)
	status := map[string]any{
		"os":              a.info.OS,
		"arch":            a.info.Arch,
		"hostname":        a.info.Hostname,
		"osVersion":       a.info.OSVersion,
		"agentVersion":    Version,
		"capabilities":    a.Capabilities(),
		"addresses":       addresses(),
		"lastHeartbeat":   now(),
		"rttMilliseconds": rtt.Milliseconds(),
		"conditions": append([]api.Condition{{
			Type: "Ready", Status: "True", Reason: "AgentHeartbeat",
			Message: fmt.Sprintf("agent %s, lease renewed", Version), LastTransitionTime: now(),
		}}, extraConditions()...),
	}
	// null removes a pod CIDR left from an earlier run with zones
	status["podCIDR"] = nil
	if podCIDRHook != nil {
		if c := podCIDRHook(); c != "" {
			status["podCIDR"] = c
		}
	}
	var m api.Machine
	err = a.c.MergePatch(ctx, machinePath(a.o.Name)+"/status", map[string]any{"status": status}, &m)
	if err == nil && m.Labels[api.LabelOS] == "" {
		// The Machine was made anew while the agent ran, for example after
		// the control plane lost its data and the machine was enrolled again.
		err = a.label(ctx)
	}
	if err != nil {
		a.setErr(err)
		return err
	}
	a.mu.Lock()
	a.lastRTT, a.lastOK, a.lastErr = rtt, time.Now(), ""
	a.mu.Unlock()
	a.writeStatusFile()
	return nil
}

func (a *Agent) setErr(err error) {
	a.mu.Lock()
	a.lastErr = err.Error()
	a.mu.Unlock()
	a.writeStatusFile()
}

func (a *Agent) heartbeatLoop(ctx context.Context) {
	t := time.NewTicker(a.o.Heartbeat)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			hctx, cancel := context.WithTimeout(ctx, a.o.Heartbeat*3)
			if err := a.heartbeat(hctx); err != nil {
				a.o.Logf("heartbeat: %v", err)
			}
			cancel()
		}
	}
}

// StatusSummary is what the status file holds.
type StatusSummary struct {
	Machine       string   `json:"machine"`
	Server        string   `json:"server"`
	OS            string   `json:"os"`
	OSVersion     string   `json:"osVersion"`
	Registered    bool     `json:"registered"`
	LastHeartbeat string   `json:"lastHeartbeat,omitempty"`
	RTTMillis     int64    `json:"rttMilliseconds"`
	Error         string   `json:"error,omitempty"`
	Runs          []string `json:"runs"`
	// Conditions besides Ready, such as ChromeDevTools on Android.
	Conditions []api.Condition `json:"conditions,omitempty"`
}

func (a *Agent) writeStatusFile() {
	if a.o.StatusFile == "" {
		return
	}
	conds := extraConditions()
	a.mu.Lock()
	s := StatusSummary{Machine: a.o.Name, Server: a.c.Server, OS: a.info.OS, OSVersion: a.info.OSVersion,
		Registered: !a.lastOK.IsZero(), RTTMillis: a.lastRTT.Milliseconds(), Error: a.lastErr, Runs: []string{},
		Conditions: conds}
	if !a.lastOK.IsZero() {
		s.LastHeartbeat = a.lastOK.UTC().Format(time.RFC3339)
	}
	for k, sv := range a.running {
		s.Runs = append(s.Runs, k+" "+sv.phase())
	}
	a.mu.Unlock()
	sort.Strings(s.Runs)
	b, _ := json.MarshalIndent(s, "", " ")
	tmp := a.o.StatusFile + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, a.o.StatusFile)
	}
}

// watchRuns lists and watches the Runs labelled with this machine, across
// namespaces, resuming from the last resourceVersion after a broken link.
func (a *Agent) watchRuns(ctx context.Context) {
	path := a.runsPath()
	b := kube.Backoff{Min: time.Second, Max: 30 * time.Second}
	rv := ""
	for ctx.Err() == nil {
		if rv == "" {
			var list api.RunList
			if err := a.c.Get(ctx, path, &list); err != nil {
				a.o.Logf("list runs: %v", err)
				kube.Sleep(ctx, b.Next())
				continue
			}
			a.sync(ctx, list.Items)
			rv = list.Metadata.ResourceVersion
		}
		next, err := a.c.WatchOnce(ctx, path, rv, 5*time.Minute, func(ev kube.Event) error {
			var r api.Run
			if err := json.Unmarshal(ev.Object, &r); err != nil {
				return err
			}
			switch ev.Type {
			case "ADDED", "MODIFIED":
				a.observe(ctx, r)
			case "DELETED":
				a.release(ctx, r)
			}
			return nil
		})
		if err != nil {
			if kube.IsStatus(err) {
				// Too old, or newer than anything a control plane that
				// lost its data has: list again.
				rv = ""
			}
			a.o.Logf("watch runs: %v", err)
			kube.Sleep(ctx, b.Next())
			continue
		}
		b.Reset()
		rv = next
	}
}

func (a *Agent) runsPath() string {
	return "/apis/uncontained.dev/v1alpha1/runs?labelSelector=" + url.QueryEscape(api.LabelMachine+"="+a.o.Name)
}

func (a *Agent) resyncLoop(ctx context.Context) {
	t := time.NewTicker(a.o.Resync)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			var list api.RunList
			if err := a.c.Get(ctx, a.runsPath(), &list); err == nil {
				a.sync(ctx, list.Items)
			}
		}
	}
}

func key(r api.Run) string { return r.Namespace + "/" + r.Name }

// sync reconciles a full list: release what is gone, then start what is new.
func (a *Agent) sync(ctx context.Context, runs []api.Run) {
	seen := map[string]bool{}
	for _, r := range runs {
		seen[key(r)] = true
	}
	a.mu.Lock()
	var gone []*supervisor
	for k, sv := range a.running {
		if !seen[k] {
			gone = append(gone, sv)
		}
	}
	a.mu.Unlock()
	for _, sv := range gone {
		a.release(ctx, sv.placed)
	}
	for _, r := range runs {
		a.observe(ctx, r)
	}
}

func (a *Agent) observe(ctx context.Context, r api.Run) {
	if r.Spec.MachineName != a.o.Name {
		a.release(ctx, r)
		return
	}
	if r.DeletionTimestamp != "" {
		a.release(ctx, r)
		return
	}
	a.mu.Lock()
	sv, ok := a.running[key(r)]
	if ok && sv.uid() != r.UID {
		// Same name, new object: the old one is gone.
		ok = false
		go sv.stop(false)
	}
	if ok {
		a.mu.Unlock()
		return
	}
	// Finished on this machine already: nothing to do.
	if r.Status.Machine == a.o.Name && (r.Status.Phase == api.PhaseSucceeded || r.Status.Phase == api.PhaseFailed) {
		a.mu.Unlock()
		return
	}
	sv = newSupervisor(a, r)
	a.running[key(r)] = sv
	a.mu.Unlock()
	go func() {
		sv.run_(ctx)
		a.mu.Lock()
		if a.running[key(r)] == sv {
			delete(a.running, key(r))
		}
		a.mu.Unlock()
		a.writeStatusFile()
	}()
	a.writeStatusFile()
}

// release stops a Run that left this machine: deleted, or moved elsewhere.
func (a *Agent) release(ctx context.Context, r api.Run) {
	a.mu.Lock()
	sv, ok := a.running[key(r)]
	if ok {
		delete(a.running, key(r))
	}
	a.mu.Unlock()
	if !ok {
		return
	}
	a.o.Logf("run %s left this machine, stopping it", key(r))
	sv.stop(true)
	a.writeStatusFile()
}

func (a *Agent) stopAll() {
	a.mu.Lock()
	all := a.running
	a.running = map[string]*supervisor{}
	a.mu.Unlock()
	for _, sv := range all {
		sv.stop(true)
	}
}

// SanitizeName makes a DNS-1123 subdomain out of a host name.
func SanitizeName(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), "-.")
	if out == "" {
		out = "machine"
	}
	if len(out) > 63 {
		out = out[:63]
	}
	return out
}

// SanitizeLabel makes a label value.
func SanitizeLabel(s string) string {
	out := SanitizeName(s)
	out = strings.ReplaceAll(out, ".", "-")
	return strings.Trim(out, "-")
}
