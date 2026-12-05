//go:build linux && !android

package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// As root on Linux the image driver runs a variant the way a container
// runtime without namespaces would: chrooted into the rootfs, with /dev and
// /proc mounted and the host's resolv.conf, so that images built for
// Docker (with their own libc and dynamic loader) run unchanged.
func isolation() string {
	if os.Geteuid() == 0 {
		return "chroot"
	}
	return "process"
}

func enterRootfs(cmd *exec.Cmd, iso *podIsolation, volume, wd, _ string) (func(), error) {
	rootfs := iso.Rootfs
	iso.Jail = ""
	type mnt struct {
		src, dst, fstype string
		flags            uintptr
	}
	mounts := []mnt{
		{"/dev", "dev", "", syscall.MS_BIND | syscall.MS_REC},
		{"proc", "proc", "proc", 0},
	}
	if volume != "" {
		mounts = append(mounts, mnt{volume, "unc-state", "", syscall.MS_BIND})
	}
	var done []string
	cleanup := func() {
		for i := len(done) - 1; i >= 0; i-- {
			_ = syscall.Unmount(done[i], syscall.MNT_DETACH)
		}
	}
	for _, m := range mounts {
		dst := filepath.Join(rootfs, m.dst)
		_ = syscall.Unmount(dst, syscall.MNT_DETACH) // left over from a crash
		if err := os.MkdirAll(dst, 0o755); err != nil {
			cleanup()
			return nil, err
		}
		if err := syscall.Mount(m.src, dst, m.fstype, m.flags, ""); err != nil {
			cleanup()
			return nil, &os.PathError{Op: "mount", Path: dst, Err: err}
		}
		done = append(done, dst)
		// A bind of a shared mount (systemd makes / shared) joins the host's
		// peer group: unmounting the copy would then unmount the host's own
		// /dev/pts. As a slave the copy still sees the host's mounts, and
		// its unmounts stay inside the rootfs.
		if m.flags&syscall.MS_BIND != 0 {
			if err := syscall.Mount("", dst, "", syscall.MS_REC|syscall.MS_SLAVE, ""); err != nil {
				cleanup()
				return nil, &os.PathError{Op: "make-rslave", Path: dst, Err: err}
			}
		}
	}
	for _, f := range []string{"/etc/resolv.conf", "/etc/hosts"} {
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
