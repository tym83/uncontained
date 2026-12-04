//go:build unix

package agent

import (
	"os"
	"os/exec"
	"syscall"

	"github.com/creack/pty"
)

// startTTY starts cmd on a new pty; the process leads a new session with
// the pty as its controlling terminal.
func startTTY(cmd *exec.Cmd, width, height uint16) (ttyProc, error) {
	attrs := &syscall.SysProcAttr{}
	if cmd.SysProcAttr != nil {
		a := *cmd.SysProcAttr
		attrs = &a
	}
	// A session leader cannot move to another process group.
	attrs.Setpgid = false
	var ws *pty.Winsize
	if width > 0 && height > 0 {
		ws = &pty.Winsize{Cols: width, Rows: height}
	}
	f, err := pty.StartWithAttrs(cmd, ws, attrs)
	if err != nil {
		return nil, err
	}
	return unixTTY{f}, nil
}

type unixTTY struct{ *os.File }

func (t unixTTY) Resize(width, height uint16) error {
	return pty.Setsize(t.File, &pty.Winsize{Cols: width, Rows: height})
}

// A pty gives the end of file by itself once the process and its children
// have closed it.
func (unixTTY) Exited() {}
