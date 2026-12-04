package agent

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// As root on illumos the image driver runs a variant in a non-global
// zone (zone_illumos.go) where zones are available, otherwise chrooted
// into the unpacked image, with /dev and /devices loopback-mounted (the
// names in /dev are links into /devices), the host's /lib and /usr/lib
// read-only when the image has none, and the host's resolver files.
func isolation() string {
	switch {
	case os.Geteuid() != 0:
		return "process"
	case zonesOK():
		return "zone"
	}
	return "chroot"
}

func enterRootfs(cmd *exec.Cmd, iso *podIsolation, volume, wd, _ string) (func(), error) {
	rootfs := iso.Rootfs
	iso.Jail = ""
	var mounted []string
	cleanup := func() {
		for i := len(mounted) - 1; i >= 0; i-- {
			if exec.Command("/usr/sbin/umount", mounted[i]).Run() != nil {
				_ = exec.Command("/usr/sbin/umount", "-f", mounted[i]).Run()
			}
		}
	}
	lofs := func(src, dst string, opts ...string) error {
		dst = filepath.Join(rootfs, dst)
		_ = exec.Command("/usr/sbin/umount", dst).Run() // left over from a crash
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
	for _, d := range []string{"/devices", "/dev"} {
		if err := lofs(d, d); err != nil {
			cleanup()
			return nil, err
		}
	}
	// Programs on illumos link libc dynamically (Go ones too, through
	// the runtime loader /usr/lib/amd64/ld.so.1): an image without its own
	// libraries gets the host's, read-only.
	for _, d := range []string{"/lib", "/usr/lib"} {
		if entries, err := os.ReadDir(filepath.Join(rootfs, d)); err == nil && len(entries) > 0 {
			continue
		}
		if err := lofs(d, d, "-o", "ro"); err != nil {
			cleanup()
			return nil, err
		}
	}
	if volume != "" {
		if err := lofs(volume, "unc-state"); err != nil {
			cleanup()
			return nil, err
		}
	}
	for _, f := range []string{"/etc/resolv.conf", "/etc/hosts", "/etc/nsswitch.conf"} {
		if b, err := os.ReadFile(f); err == nil {
			_ = os.MkdirAll(filepath.Join(rootfs, "etc"), 0o755)
			_ = os.Remove(filepath.Join(rootfs, f))
			_ = os.WriteFile(filepath.Join(rootfs, f), b, 0o644)
		}
	}
	cmd.Dir = wd
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Chroot: rootfs}
	return cleanup, nil
}
