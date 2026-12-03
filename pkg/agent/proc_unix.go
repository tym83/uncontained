//go:build unix

package agent

import (
	"os/exec"
	"syscall"
	"time"
)

// The process gets its own group so that stopping a Run stops its children.
func setProcAttr(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

func killTree(cmd *exec.Cmd) {
	pgid := -cmd.Process.Pid
	_ = syscall.Kill(pgid, syscall.SIGTERM)
	go func() {
		time.Sleep(5 * time.Second)
		_ = syscall.Kill(pgid, syscall.SIGKILL)
	}()
}
