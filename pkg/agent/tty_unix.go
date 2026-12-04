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
	attrs.Setsid, attrs.Setctty, attrs.Ctty = true, true, 0
	p, t, err := pty.Open()
	if err != nil {
		return nil, err
	}
	defer t.Close()
	// On illumos the terminal STREAMS modules must be on the pty before
	// the process looks at it (isatty, zlogin -i).
	if err := pushTermModules(t); err != nil {
		_ = p.Close()
		return nil, err
	}
	if ws != nil {
		if err := pty.Setsize(p, ws); err != nil {
			_ = p.Close()
			return nil, err
		}
	}
	if cmd.Stdin == nil {
		cmd.Stdin = t
	}
	if cmd.Stdout == nil {
		cmd.Stdout = t
	}
	if cmd.Stderr == nil {
		cmd.Stderr = t
	}
	cmd.SysProcAttr = attrs
	if err := cmd.Start(); err != nil {
		_ = p.Close()
		return nil, err
	}
	return unixTTY{p}, nil
}

type unixTTY struct{ *os.File }

func (t unixTTY) Resize(width, height uint16) error {
	return pty.Setsize(t.File, &pty.Winsize{Cols: width, Rows: height})
}

// A pty gives the end of file by itself once the process and its children
// have closed it.
func (unixTTY) Exited() {}
