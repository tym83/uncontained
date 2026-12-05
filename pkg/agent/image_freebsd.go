package agent

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// As root on FreeBSD the image driver runs a variant in a jail: jail(8)
// creates a non-persistent jail rooted at the unpacked image, with the
// host's network stack (ip4/ip6 inherit), its own host name and a devfs
// limited by the standard jail ruleset, and starts the entrypoint in it;
// the jail goes away with its last process.
func isolation() string {
	if os.Geteuid() == 0 {
		return "jail"
	}
	return "process"
}

func enterRootfs(cmd *exec.Cmd, iso *podIsolation, volume, wd, hostname string) (func(), error) {
	rootfs := iso.Rootfs
	var mounted []string
	// jail(8) creates the jail persistent and clears persist only after
	// the command has started; when the agent stops jail(8) itself, the jail
	// outlives the Run with no processes in it. Removing it by name also
	// kills whatever still runs there.
	removeJail := func() {
		if iso.Jail != "" {
			_ = exec.Command("/usr/sbin/jail", "-r", iso.Jail).Run()
		}
	}
	cleanup := func() {
		removeJail()
		for i := len(mounted) - 1; i >= 0; i-- {
			_ = exec.Command("/sbin/umount", "-f", mounted[i]).Run()
		}
	}
	mount := func(args ...string) error {
		dst := args[len(args)-1]
		_ = exec.Command("/sbin/umount", "-f", dst).Run() // left over from a crash
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return err
		}
		if out, err := exec.Command("/sbin/mount", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("mount %s: %v: %s", dst, err, strings.TrimSpace(string(out)))
		}
		mounted = append(mounted, dst)
		return nil
	}
	removeJail() // left over from a crash
	dev := filepath.Join(rootfs, "dev")
	if err := mount("-t", "devfs", "devfs", dev); err != nil {
		return nil, err
	}
	// Ruleset 4 (devfsrules_jail) hides the host's disks and the like.
	_ = exec.Command("/sbin/devfs", "-m", dev, "ruleset", "4").Run()
	_ = exec.Command("/sbin/devfs", "-m", dev, "rule", "applyset").Run()
	if volume != "" {
		if err := mount("-t", "nullfs", volume, filepath.Join(rootfs, "unc-state")); err != nil {
			cleanup()
			return nil, err
		}
	}
	for _, f := range []string{"/etc/resolv.conf", "/etc/hosts"} {
		if b, err := os.ReadFile(f); err == nil {
			_ = os.MkdirAll(filepath.Join(rootfs, "etc"), 0o755)
			_ = os.Remove(filepath.Join(rootfs, f))
			_ = os.WriteFile(filepath.Join(rootfs, f), b, 0o644)
		}
	}
	if hostname == "" {
		hostname, _ = os.Hostname()
	}
	// jail(8) has no working directory parameter: a command in a jail
	// starts in its root. "command" takes the rest of the line.
	// The jail is named after the Run, so that jexec(8) finds it.
	args := []string{"/usr/sbin/jail", "-c", "name=" + iso.Jail, "path=" + rootfs, "host.hostname=" + hostname,
		"ip4=inherit", "ip6=inherit", "allow.raw_sockets", "command=" + cmd.Path}
	if len(cmd.Args) > 1 {
		args = append(args, cmd.Args[1:]...)
	}
	_ = wd
	cmd.Path, cmd.Args = "/usr/sbin/jail", args
	return cleanup, nil
}
