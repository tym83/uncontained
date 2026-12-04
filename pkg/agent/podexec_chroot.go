//go:build (linux && !android) || illumos

package agent

import (
	"os/exec"
	"syscall"
)

// chrootCommand starts argv in the Run's root, the way the image driver
// started the Run itself: the path is resolved by the kernel after the
// chroot.
func chrootCommand(iso podIsolation, argv []string) *exec.Cmd {
	dir := iso.Dir
	if dir == "" {
		dir = "/"
	}
	cmd := &exec.Cmd{Path: lookInRootfs(iso.Rootfs, argv[0], iso.Env), Args: argv, Dir: dir}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Chroot: iso.Rootfs}
	return cmd
}
