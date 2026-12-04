package agent

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
)

// Zones. As root in the global zone of an illumos system that has the
// zone tools and the chosen brand, the image driver runs a Pod's
// containers in a non-global zone of their own (isolation=zone):
//
//   - The brand is "sparse" (OmniOS): the zone shares the global zone's
//     /usr, /lib and /sbin read-only and weighs a few megabytes. One
//     template zone (unc-template) is installed once from the package
//     repository and booted once, so that its service repository is
//     ready (about two and a half minutes on the stand together); every
//     Pod gets a ZFS clone of it (zoneadm clone, about 6 s) that boots
//     to its address in about 13 s, and the zone is halted and removed when the Pod's last
//     container is gone.
//   - The image's filesystem is loopback-mounted into the running zone
//     at /unc/<run>/root (with the zone's own /dev, the host's /lib and
//     /usr/lib read-only when the image has none), and the entrypoint
//     runs there through zlogin, chrooted by the agent binary itself
//     ("uncontained-agent zone-exec", mounted read-only at /unc/bin), so
//     environment values never appear on a command line.
//   - Network: exclusive IP. Each zone gets a VNIC on the etherstub
//     uncstub0 with an address from the machine's pod CIDR (default
//     10.250.0.0/24, the first address is the global zone's, which
//     routes); the node provider picks the Pod's address from that CIDR.
//     Other hosts reach Pods through a route to the CIDR via the machine.
//   - Limits: the Pod's CPU and memory limits become capped-cpu (ncpus)
//     and capped-memory (physical and swap) of the zone.
//
// Without root, outside the global zone, or without zoneadm and the
// brand, the driver falls back to chroot (root) or a process.

var (
	// DisableZones keeps illumos on chroot even where zones work.
	DisableZones bool
	// ZoneBrand is the brand of the zones (and of the template).
	ZoneBrand = "sparse"
	// ZonePodCIDR is the subnet of the zones' exclusive-IP addresses.
	ZonePodCIDR = "10.250.0.0/24"
	// ZoneRoot is the directory (a ZFS dataset) under which zones live.
	ZoneRoot = "/zones"
)

const (
	zoneTemplate = "unc-template"
	zonePrefix   = "unc-"
	etherstub    = "uncstub0"
	gatewayVNIC  = "uncgw0"
	// zoneLinger keeps a zone without containers for a moment, so that a
	// restarted container finds its Pod's zone still running.
	zoneLinger = 3 * time.Second
)

var zonesOK = sync.OnceValue(func() bool {
	if DisableZones || os.Geteuid() != 0 {
		return false
	}
	if out, err := exec.Command("/usr/bin/zonename").Output(); err != nil || strings.TrimSpace(string(out)) != "global" {
		return false
	}
	for _, f := range []string{"/usr/sbin/zoneadm", "/usr/sbin/zonecfg", "/usr/sbin/zlogin", "/usr/sbin/dladm",
		"/usr/lib/brand/" + ZoneBrand + "/config.xml"} {
		if _, err := os.Stat(f); err != nil {
			return false
		}
	}
	if _, _, err := net.ParseCIDR(ZonePodCIDR); err != nil {
		return false
	}
	return true
})

func init() {
	podCIDRHook = func() string {
		if isolation() == "zone" {
			return ZonePodCIDR
		}
		return ""
	}
}

type zone struct {
	name, vnic, ip string
	refs           int
	gen            int // bumped on every acquire, so that a stale teardown is skipped
	ready          chan struct{}
	err            error // why the zone could not be made, once ready is closed
}

var zones = struct {
	sync.Mutex
	m     map[string]*zone         // sandbox key -> zone
	dying map[string]chan struct{} // zone name -> closed when it is removed
	ready bool                     // template, network and leftovers done
}{m: map[string]*zone{}, dying: map[string]chan struct{}{}}

// removeZone takes a zone out of the map and destroys it without holding
// the lock; a new zone of the same name waits for that. With idle set, a
// zone that got a container back meanwhile stays.
func removeZone(key string, z *zone, idle bool, gen int) {
	zones.Lock()
	if idle && (zones.m[key] != z || z.refs > 0 || z.gen != gen) {
		zones.Unlock()
		return
	}
	if zones.m[key] == z {
		delete(zones.m, key)
	}
	done := make(chan struct{})
	zones.dying[z.name] = done
	zones.Unlock()
	zoneDestroy(z)
	zones.Lock()
	delete(zones.dying, z.name)
	zones.Unlock()
	close(done)
}

func zoneRun(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %v: %s", path.Base(name), strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func zoneState(name string) string {
	out, err := exec.Command("/usr/sbin/zoneadm", "-z", name, "list", "-p").Output()
	if err != nil {
		return ""
	}
	// zoneid:zonename:state:zonepath:uuid:brand:ip-type
	f := strings.Split(strings.TrimSpace(string(out)), ":")
	if len(f) < 3 {
		return ""
	}
	return f[2]
}

// zoneSetup runs once: the zone root dataset, the etherstub with the
// global zone's address on it and forwarding, the template zone, and the
// removal of zones left over from an earlier agent. Called with zones
// locked.
func zoneSetup() error {
	if zones.ready {
		return nil
	}
	if _, err := os.Stat(ZoneRoot); err != nil {
		out, err := exec.Command("/usr/sbin/zfs", "list", "-H", "-o", "name", "/").Output()
		if err != nil {
			return fmt.Errorf("find the root pool: %v", err)
		}
		pool, _, _ := strings.Cut(strings.TrimSpace(string(out)), "/")
		if err := zoneRun("/usr/sbin/zfs", "create", "-o", "mountpoint="+ZoneRoot, pool+filepath.Clean(ZoneRoot)); err != nil {
			return err
		}
	}
	_, cidr, _ := net.ParseCIDR(ZonePodCIDR)
	gw := nthIP(cidr, 1)
	ones, _ := cidr.Mask.Size()
	if exec.Command("/usr/sbin/dladm", "show-etherstub", etherstub).Run() != nil {
		if err := zoneRun("/usr/sbin/dladm", "create-etherstub", "-t", etherstub); err != nil {
			return err
		}
	}
	if exec.Command("/usr/sbin/dladm", "show-vnic", gatewayVNIC).Run() != nil {
		if err := zoneRun("/usr/sbin/dladm", "create-vnic", "-t", "-l", etherstub, gatewayVNIC); err != nil {
			return err
		}
	}
	if exec.Command("/usr/sbin/ipadm", "show-addr", gatewayVNIC+"/v4").Run() != nil {
		_ = exec.Command("/usr/sbin/ipadm", "create-if", "-t", gatewayVNIC).Run()
		if err := zoneRun("/usr/sbin/ipadm", "create-addr", "-t", "-T", "static", "-a", fmt.Sprintf("%s/%d", gw, ones), gatewayVNIC+"/v4"); err != nil {
			return err
		}
	}
	_ = zoneRun("/usr/sbin/routeadm", "-u", "-e", "ipv4-forwarding")

	// Zones of an earlier agent (crashed or restarted) are not ours to
	// reuse: their Runs start again from scratch.
	if out, err := exec.Command("/usr/sbin/zoneadm", "list", "-cp").Output(); err == nil {
		for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			f := strings.Split(l, ":")
			if len(f) > 2 && strings.HasPrefix(f[1], zonePrefix) && f[1] != zoneTemplate {
				zoneDestroy(&zone{name: f[1], vnic: vnicName(f[1])})
			}
		}
	}

	switch zoneState(zoneTemplate) {
	case "installed":
	case "running":
		_ = zoneRun("/usr/sbin/zoneadm", "-z", zoneTemplate, "halt")
	case "":
		start := time.Now()
		cfg := fmt.Sprintf("create -b\nset brand=%s\nset zonepath=%s\nset autoboot=false\nset ip-type=exclusive\n",
			ZoneBrand, filepath.Join(ZoneRoot, zoneTemplate))
		if err := zonecfg(zoneTemplate, cfg); err != nil {
			return err
		}
		if err := zoneRun("/usr/sbin/zoneadm", "-z", zoneTemplate, "install"); err != nil {
			_ = exec.Command("/usr/sbin/zonecfg", "-z", zoneTemplate, "delete", "-F").Run()
			return err
		}
		// The first boot of a zone imports the SMF manifests, which takes
		// about a minute; clones of a zone booted once skip it.
		if err := zoneRun("/usr/sbin/zoneadm", "-z", zoneTemplate, "boot"); err != nil {
			return err
		}
		deadline := time.Now().Add(5 * time.Minute)
		for time.Now().Before(deadline) {
			out, _ := exec.Command("/usr/sbin/zlogin", zoneTemplate, "/usr/bin/svcs", "-H", "-o", "state", "svc:/milestone/multi-user:default").Output()
			if strings.TrimSpace(string(out)) == "online" {
				break
			}
			time.Sleep(time.Second)
		}
		if err := zoneRun("/usr/sbin/zoneadm", "-z", zoneTemplate, "halt"); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "zone template %s installed and booted once in %s\n", zoneTemplate, time.Since(start).Round(time.Second))
	default:
		// half-installed: start over
		_ = exec.Command("/usr/sbin/zoneadm", "-z", zoneTemplate, "uninstall", "-F").Run()
		_ = exec.Command("/usr/sbin/zonecfg", "-z", zoneTemplate, "delete", "-F").Run()
		return errors.New("zone template was incomplete and has been removed; retrying")
	}
	zones.ready = true
	return nil
}

func zonecfg(name, cmds string) error {
	f, err := os.CreateTemp("", "unc-zonecfg-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(cmds + "commit\n"); err != nil {
		f.Close()
		return err
	}
	f.Close()
	return zoneRun("/usr/sbin/zonecfg", "-z", name, "-f", f.Name())
}

func nthIP(n *net.IPNet, i uint32) net.IP {
	ip := n.IP.To4()
	v := binary.BigEndian.Uint32(ip) + i
	out := make(net.IP, 4)
	binary.BigEndian.PutUint32(out, v)
	return out
}

func zoneName(key string) string {
	h := sha256.Sum256([]byte(key))
	return zonePrefix + hex.EncodeToString(h[:6])
}

// vnicName: link names start with a letter, end with a number without a
// leading zero and have at most 31 characters.
func vnicName(zone string) string { return "uncv" + strings.TrimPrefix(zone, zonePrefix) + "x0" }

// zoneAddress picks the zone's address: the one the node provider chose
// when it lies in the pod CIDR and is free, else the lowest free one.
func zoneAddress(want string) (string, error) {
	_, cidr, _ := net.ParseCIDR(ZonePodCIDR)
	used := map[string]bool{}
	for _, z := range zones.m {
		used[z.ip] = true
	}
	if ip := net.ParseIP(want); ip != nil && cidr.Contains(ip) && !used[ip.String()] &&
		!ip.Equal(cidr.IP) && !ip.Equal(nthIP(cidr, 1)) {
		return ip.String(), nil
	}
	ones, bits := cidr.Mask.Size()
	size := uint32(1) << uint(bits-ones)
	for i := uint32(2); i+1 < size; i++ {
		if ip := nthIP(cidr, i).String(); !used[ip] {
			return ip, nil
		}
	}
	return "", errors.New("no free address in the pod CIDR " + ZonePodCIDR)
}

// acquireZone returns the running zone of a sandbox, creating it. Zones
// of different sandboxes are made in parallel; the containers of one
// sandbox wait for its zone.
func acquireZone(key string, spec api.RunSpec) (*zone, error) {
	zones.Lock()
	if z := zones.m[key]; z != nil {
		z.refs++
		z.gen++
		zones.Unlock()
		<-z.ready
		if z.err != nil {
			return nil, z.err
		}
		return z, nil
	}
	if err := zoneSetup(); err != nil {
		zones.Unlock()
		return nil, err
	}
	name := zoneName(key)
	ip, err := zoneAddress(spec.PodIP)
	if err != nil {
		zones.Unlock()
		return nil, err
	}
	z := &zone{name: name, vnic: vnicName(name), ip: ip, refs: 1, ready: make(chan struct{})}
	zones.m[key] = z
	dying := zones.dying[name]
	zones.Unlock()

	if dying != nil {
		<-dying
	}
	zoneDestroy(z) // a leftover of the same name
	if err := zoneCreate(z, spec); err != nil {
		z.err = fmt.Errorf("zone %s: %w", z.name, err)
		close(z.ready)
		removeZone(key, z, false, 0)
		return nil, z.err
	}
	close(z.ready)
	return z, nil
}

func zoneCreate(z *zone, spec api.RunSpec) error {
	_, cidr, _ := net.ParseCIDR(ZonePodCIDR)
	ones, _ := cidr.Mask.Size()
	if err := zoneRun("/usr/sbin/dladm", "create-vnic", "-t", "-l", etherstub, z.vnic); err != nil {
		return err
	}
	cfg := fmt.Sprintf("create -b\nset brand=%s\nset zonepath=%s\nset autoboot=false\nset ip-type=exclusive\n"+
		"add net\nset physical=%s\nset allowed-address=%s/%d\nset defrouter=%s\nend\n",
		ZoneBrand, filepath.Join(ZoneRoot, z.name), z.vnic, z.ip, ones, nthIP(cidr, 1))
	if l := spec.Limits; l != nil {
		if l.MilliCPU > 0 {
			cfg += fmt.Sprintf("add capped-cpu\nset ncpus=%s\nend\n", strconv.FormatFloat(math.Max(float64(l.MilliCPU)/1000, 0.01), 'f', -1, 64))
		}
		if l.Memory > 0 {
			mb := (l.Memory + 1<<20 - 1) >> 20
			cfg += fmt.Sprintf("add capped-memory\nset physical=%dm\nset swap=%dm\nend\n", mb, mb)
		}
	}
	if err := zonecfg(z.name, cfg); err != nil {
		return err
	}
	if err := zoneRun("/usr/sbin/zoneadm", "-z", z.name, "clone", zoneTemplate); err != nil {
		return err
	}
	root := filepath.Join(ZoneRoot, z.name, "root")
	if h := spec.Hostname; h != "" {
		_ = os.WriteFile(filepath.Join(root, "etc", "nodename"), []byte(h+"\n"), 0o644)
	}
	for _, f := range []string{"/etc/resolv.conf", "/etc/nsswitch.conf"} {
		if b, err := os.ReadFile(f); err == nil {
			_ = os.WriteFile(filepath.Join(root, f), b, 0o644)
		}
	}
	if err := zoneRun("/usr/sbin/zoneadm", "-z", z.name, "boot"); err != nil {
		return err
	}
	// The zone is usable once its address is up and its node name set.
	deadline := time.Now().Add(2 * time.Minute)
	for {
		out, err := exec.Command("/usr/sbin/zlogin", z.name, "/usr/sbin/ipadm", "show-addr", "-p", "-o", "addr").Output()
		if err == nil && strings.Contains(string(out), z.ip+"/") {
			st, _ := exec.Command("/usr/bin/svcs", "-z", z.name, "-H", "-o", "state", "svc:/system/identity:node").Output()
			if strings.TrimSpace(string(st)) == "online" {
				break
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("zone %s: address %s not up after boot", z.name, z.ip)
		}
		time.Sleep(500 * time.Millisecond)
	}
	// The agent binary, read-only, launches the entrypoint inside.
	self, err := os.Executable()
	if err != nil {
		return err
	}
	bin := filepath.Join(root, "unc", "bin", "uncontained-agent")
	_ = os.MkdirAll(filepath.Dir(bin), 0o755)
	if err := os.WriteFile(bin, nil, 0o755); err != nil {
		return err
	}
	return zoneRun("/usr/sbin/mount", "-F", "lofs", "-o", "ro", self, bin)
}

// zoneDestroy halts and removes a zone and its VNIC, whatever state it is in.
func zoneDestroy(z *zone) {
	root := filepath.Join(ZoneRoot, z.name, "root")
	unmountBelow(root + "/unc")
	_ = exec.Command("/usr/sbin/zoneadm", "-z", z.name, "halt").Run()
	_ = exec.Command("/usr/sbin/zoneadm", "-z", z.name, "uninstall", "-F").Run()
	_ = exec.Command("/usr/sbin/zonecfg", "-z", z.name, "delete", "-F").Run()
	_ = exec.Command("/usr/sbin/dladm", "delete-vnic", "-t", z.vnic).Run()
	_ = exec.Command("/usr/sbin/dladm", "delete-vnic", z.vnic).Run()
}

// unmountBelow unmounts everything mounted under dir, deepest first.
func unmountBelow(dir string) {
	out, err := os.ReadFile("/etc/mnttab")
	if err != nil {
		return
	}
	var ms []string
	for _, l := range strings.Split(string(out), "\n") {
		f := strings.Split(l, "\t")
		if len(f) > 1 && (f[1] == dir || strings.HasPrefix(f[1], dir+"/")) {
			ms = append(ms, f[1])
		}
	}
	for i := len(ms) - 1; i >= 0; i-- {
		if exec.Command("/usr/sbin/umount", ms[i]).Run() != nil {
			_ = exec.Command("/usr/sbin/umount", "-f", ms[i]).Run()
		}
	}
}

// releaseZone drops a container's hold on its zone; the zone goes away a
// moment after its last container, unless one comes back meanwhile.
func releaseZone(key string) {
	zones.Lock()
	z := zones.m[key]
	if z == nil {
		zones.Unlock()
		return
	}
	z.refs--
	gen, refs := z.gen, z.refs
	zones.Unlock()
	if refs > 0 {
		return
	}
	go func() {
		time.Sleep(zoneLinger)
		removeZone(key, z, true, gen)
	}()
}

// zoneSpec is what zone-exec runs inside the zone.
type zoneSpec struct {
	Root string   `json:"root"`
	Dir  string   `json:"dir"`
	Path string   `json:"path"`
	Args []string `json:"args"`
	Env  []string `json:"env"`
	Pid  string   `json:"pid"`
	// TTY runs the command on a pseudo-terminal opened in the zone (exec
	// -t), Cols and Rows its size.
	TTY  bool   `json:"tty,omitempty"`
	Cols uint16 `json:"cols,omitempty"`
	Rows uint16 `json:"rows,omitempty"`
}

// zoneProc is a container started in a zone.
type zoneProc struct {
	zone, ip string
	cleanup  func()
	stop     func()
}

// enterZone prepares cmd (a command inside the image's filesystem, with
// its environment) to run in the Pod's zone: it acquires the zone, mounts
// the filesystem into it and turns cmd into a zlogin of zone-exec.
func enterZone(cmd *exec.Cmd, rootfs, volume, wd, runID string, spec api.RunSpec) (*zoneProc, error) {
	key := spec.Sandbox
	if key == "" {
		key = "run-" + runID
	}
	z, err := acquireZone(key, spec)
	if err != nil {
		return nil, err
	}
	zroot := filepath.Join(ZoneRoot, z.name, "root")
	id := "r" + strings.ReplaceAll(runID, "-", "")
	inZone := "/unc/" + id
	host := filepath.Join(zroot, "unc", id)
	var mounted []string
	cleanup := func() {
		for i := len(mounted) - 1; i >= 0; i-- {
			if exec.Command("/usr/sbin/umount", mounted[i]).Run() != nil {
				_ = exec.Command("/usr/sbin/umount", "-f", mounted[i]).Run()
			}
		}
		_ = os.RemoveAll(host)
		_ = os.Remove(host + ".json")
		_ = os.Remove(host + ".pid")
		releaseZone(key)
	}
	lofs := func(src, dst string, opts ...string) error {
		_ = exec.Command("/usr/sbin/umount", dst).Run()
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return err
		}
		args := append(append([]string{"-F", "lofs"}, opts...), src, dst)
		if out, err := exec.Command("/usr/sbin/mount", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("mount %s: %v: %s", dst, err, strings.TrimSpace(string(out)))
		}
		mounted = append(mounted, dst)
		return nil
	}
	fail := func(err error) (*zoneProc, error) {
		cleanup()
		return nil, err
	}
	for _, f := range []string{"/etc/resolv.conf", "/etc/hosts", "/etc/nsswitch.conf"} {
		if b, err := os.ReadFile(filepath.Join(zroot, f)); err == nil {
			_ = os.MkdirAll(filepath.Join(rootfs, "etc"), 0o755)
			_ = os.Remove(filepath.Join(rootfs, f))
			_ = os.WriteFile(filepath.Join(rootfs, f), b, 0o644)
		}
	}
	croot := filepath.Join(host, "root")
	if err := lofs(rootfs, croot); err != nil {
		return fail(err)
	}
	// The zone's own /dev (only the devices a zone may have), not the host's.
	if err := lofs(filepath.Join(zroot, "dev"), filepath.Join(croot, "dev")); err != nil {
		return fail(err)
	}
	for _, d := range []string{"/lib", "/usr/lib"} {
		if entries, err := os.ReadDir(filepath.Join(rootfs, d)); err == nil && len(entries) > 0 {
			continue
		}
		if err := lofs(d, filepath.Join(croot, d), "-o", "ro"); err != nil {
			return fail(err)
		}
	}
	if volume != "" {
		if err := lofs(volume, filepath.Join(croot, "unc-state")); err != nil {
			return fail(err)
		}
	}
	zs := zoneSpec{Root: inZone + "/root", Dir: wd, Path: cmd.Path, Args: cmd.Args, Env: cmd.Env, Pid: inZone + ".pid"}
	b, _ := json.Marshal(zs)
	if err := os.WriteFile(host+".json", b, 0o600); err != nil {
		return fail(err)
	}
	pidFile := host + ".pid"
	_ = os.Remove(pidFile)
	cmd.Path = "/usr/sbin/zlogin"
	cmd.Args = []string{"zlogin", z.name, "/unc/bin/uncontained-agent", "zone-exec", inZone + ".json"}
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin", "LANG=C"}
	cmd.Dir = "/"
	stop := func() {
		// zlogin does not pass signals on: signal the process itself.
		b, err := os.ReadFile(pidFile)
		if err != nil {
			return
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || pid <= 1 {
			return
		}
		_ = syscall.Kill(pid, syscall.SIGTERM)
		go func() {
			time.Sleep(5 * time.Second)
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}()
	}
	return &zoneProc{zone: z.name, ip: z.ip, cleanup: cleanup, stop: stop}, nil
}

// ZoneExec is "uncontained-agent zone-exec <spec>", run by zlogin inside
// the zone: it records its pid, enters the image's filesystem and becomes
// the entrypoint.
func ZoneExec(file string) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	_ = os.Remove(file)
	var zs zoneSpec
	if err := json.Unmarshal(b, &zs); err != nil {
		return err
	}
	if zs.TTY {
		os.Exit(zoneExecTTY(zs))
	}
	if zs.Pid != "" {
		_ = os.WriteFile(zs.Pid, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o644)
	}
	if err := syscall.Chroot(zs.Root); err != nil {
		return fmt.Errorf("chroot %s: %w", zs.Root, err)
	}
	if err := os.Chdir(zs.Dir); err != nil {
		_ = os.Chdir("/")
	}
	return syscall.Exec(zs.Path, zs.Args, zs.Env)
}

// zoneCommand builds a command that runs argv inside the zone of a Run,
// in its filesystem (exec into a Pod). Like a container's entrypoint, it
// goes through zone-exec with a 0600 spec file in the zone, so that the
// environment never appears in process arguments; zlogin itself passes on
// none of the agent's environment. A terminal is opened by zone-exec
// inside the zone: zlogin -i, which would open one, drops the last output
// of a short command, so zlogin carries the bytes over pipes.
func zoneCommand(iso podIsolation, argv []string) (*exec.Cmd, error) {
	id := "r" + strings.ReplaceAll(iso.Run, "-", "")
	var nonce [6]byte
	_, _ = rand.Read(nonce[:])
	name := id + ".exec-" + hex.EncodeToString(nonce[:]) + ".json"
	zs := zoneSpec{Root: "/unc/" + id + "/root", Dir: iso.Dir, Path: lookInRootfs(iso.Rootfs, argv[0], iso.Env), Args: argv, Env: iso.Env,
		TTY: iso.TTY, Cols: iso.Width, Rows: iso.Height}
	b, err := json.Marshal(zs)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(ZoneRoot, iso.Zone, "root", "unc", name), b, 0o600); err != nil {
		return nil, err
	}
	return &exec.Cmd{Path: "/usr/sbin/zlogin", Args: []string{"zlogin", iso.Zone, "/unc/bin/uncontained-agent", "zone-exec", "/unc/" + name},
		Env: []string{"PATH=/usr/sbin:/usr/bin", "LANG=C"}}, nil
}

// zoneExecTTY runs a zone-exec spec on a pseudo-terminal inside the zone,
// copying stdin to it and its output to stdout, and returns the exit code.
// Bytes pass raw, so ^C reaches the terminal's line discipline as on any
// terminal.
func zoneExecTTY(zs zoneSpec) int {
	p, t, err := pty.Open()
	if err != nil {
		fmt.Fprintln(os.Stderr, "pty:", err)
		return 126
	}
	if err := pushTermModules(t); err != nil {
		fmt.Fprintln(os.Stderr, "pty:", err)
		return 126
	}
	if zs.Cols > 0 && zs.Rows > 0 {
		_ = pty.Setsize(p, &pty.Winsize{Cols: zs.Cols, Rows: zs.Rows})
	}
	dir := zs.Dir
	if dir == "" {
		dir = "/"
	}
	cmd := &exec.Cmd{Path: zs.Path, Args: zs.Args, Env: zs.Env, Dir: dir, Stdin: t, Stdout: t, Stderr: t,
		SysProcAttr: &syscall.SysProcAttr{Chroot: zs.Root, Setsid: true, Setctty: true, Ctty: 0}}
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 127
	}
	_ = t.Close()
	go func() {
		_, _ = io.Copy(p, os.Stdin)
		_, _ = p.Write([]byte{4}) // stdin ended: ^D, as a terminal would send
	}()
	out := make(chan struct{})
	go func() {
		_, _ = io.Copy(os.Stdout, p)
		close(out)
	}()
	werr := cmd.Wait()
	select {
	case <-out:
	case <-time.After(2 * time.Second):
	}
	var ee *exec.ExitError
	switch {
	case werr == nil:
		return 0
	case errors.As(werr, &ee):
		return ee.ExitCode()
	}
	return 1
}
