//go:build !js

package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tym83/uncontained/pkg/tunnel"
)

// podIsolation describes where a running Run's process lives, so that a
// command can be started next to it (`kubectl exec`): podCommand in
// podexec_<os>.go builds that command for the kind.
type podIsolation struct {
	// Kind is process, chroot, jail, zone or wasm.
	Kind string
	// Rootfs is the host path of the Run's filesystem ("" for a plain
	// command without an image).
	Rootfs string
	// Jail is the FreeBSD jail's name, Zone the illumos zone's.
	Jail, Zone string
	// Run is the Run's UID: a zone holds the filesystems of all the
	// Pod's containers, each under a directory named after its Run.
	Run string
	// TTY, Width and Height describe the terminal of one exec. A zone
	// gets its terminal inside (zone-exec opens it), the other kinds on
	// the agent's side.
	TTY           bool
	Width, Height uint16
	// Env is the environment the Run's process got.
	Env []string
	// Dir is its working directory: inside the root for chroot, jail and
	// zone, a host path for a process.
	Dir string
}

// isolated is a process that knows its isolation.
type isolated interface{ isolation() podIsolation }

func (p *execProcess) isolation() podIsolation { return p.iso }

// lookupRun finds the running process of a Run on this machine.
func (a *Agent) lookupRun(ns, name string) (*supervisor, process, error) {
	a.mu.Lock()
	sv := a.running[ns+"/"+name]
	a.mu.Unlock()
	if sv == nil {
		return nil, nil, fmt.Errorf("run %s/%s is not on machine %s", ns, name, a.o.Name)
	}
	sv.mu.Lock()
	proc := sv.proc
	sv.mu.Unlock()
	if proc == nil {
		return sv, nil, fmt.Errorf("run %s/%s is not running", ns, name)
	}
	return sv, proc, nil
}

// serveExec runs a command inside a Run's isolation and carries its
// standard streams, terminal size and exit code over the stream.
func (a *Agent) serveExec(ctx context.Context, req tunnel.Request, st io.ReadWriteCloser) {
	fw := tunnel.NewFrameWriter(st)
	fail := func(err error) { _ = fw.Exit(-1, err) }
	if a.o.DisableExec {
		fail(errors.New("processes are not available on this machine"))
		return
	}
	_, proc, err := a.lookupRun(req.Namespace, req.Run)
	if err != nil {
		fail(err)
		return
	}
	ip, ok := proc.(isolated)
	if !ok {
		fail(errors.New("this run has no process to exec next to"))
		return
	}
	iso := ip.isolation()
	if iso.Kind == "wasm" {
		fail(errors.New("a wasm module has no processes to exec into"))
		return
	}
	if len(req.Command) == 0 {
		fail(errors.New("no command"))
		return
	}
	iso.Env = append([]string(nil), iso.Env...)
	if req.TTY {
		// What a container runtime sets for a terminal; a plain process
		// would otherwise inherit the agent's own TERM.
		iso.Env = append(withoutEnv(iso.Env, "TERM"), "TERM=xterm")
	}
	iso.TTY, iso.Width, iso.Height = req.TTY, req.Width, req.Height
	cmd, err := podCommand(iso, req.Command)
	if err != nil {
		fail(err)
		return
	}
	if cmd.Env == nil {
		cmd.Env = iso.Env
	}
	a.o.Logf("exec in %s/%s (%s): %q tty=%v", req.Namespace, req.Run, iso.Kind, req.Command, req.TTY)

	var (
		stdin   io.WriteCloser
		resize  func(w, h uint16) error
		outDone = make(chan struct{})
		term    ttyProc
	)
	if req.TTY && iso.Kind != "zone" {
		term, err = startTTY(cmd, req.Width, req.Height)
		if err != nil {
			fail(fmt.Errorf("start with a terminal: %w", err))
			return
		}
		stdin, resize = term, term.Resize
		go func() {
			_, _ = io.Copy(fw.Writer(tunnel.FrameStdout), term)
			close(outDone)
		}()
	} else {
		if req.Stdin {
			stdin, err = cmd.StdinPipe()
			if err != nil {
				fail(err)
				return
			}
		}
		cmd.Stdout, cmd.Stderr = fw.Writer(tunnel.FrameStdout), fw.Writer(tunnel.FrameStderr)
		// A child that keeps the output open must not hold the exec.
		cmd.WaitDelay = 2 * time.Second
		if err := cmd.Start(); err != nil {
			fail(err)
			return
		}
		close(outDone)
	}

	// Frames from the client: stdin, its end, terminal sizes. When the
	// stream breaks, the command is killed.
	go func() {
		for {
			typ, p, err := tunnel.ReadFrame(st)
			if err != nil {
				if cmd.Process != nil {
					_ = cmd.Process.Kill()
				}
				if stdin != nil && term == nil {
					_ = stdin.Close()
				}
				return
			}
			switch typ {
			case tunnel.FrameStdin:
				if stdin != nil {
					_, _ = stdin.Write(p)
				}
			case tunnel.FrameStdinEOF:
				if stdin != nil {
					if term != nil {
						_, _ = term.Write([]byte{4}) // ^D, as a terminal would send
					} else {
						_ = stdin.Close()
					}
				}
			case tunnel.FrameResize:
				if w, h, ok := tunnel.ParseResize(p); ok && resize != nil {
					_ = resize(w, h)
				}
			}
		}
	}()

	werr := cmd.Wait()
	if term != nil {
		term.Exited()
	}
	code := 0
	var ee *exec.ExitError
	switch {
	case errors.As(werr, &ee):
		code = ee.ExitCode()
		werr = nil
	case errors.Is(werr, exec.ErrWaitDelay):
		werr = nil
	}
	// The terminal's last output (a background child may keep the
	// terminal open: then it is cut off), then the exit code.
	select {
	case <-outDone:
	case <-time.After(4 * time.Second):
	}
	if term != nil {
		_ = term.Close()
	}
	_ = fw.Exit(code, werr)
}

// serveAttach follows a Run's output: what its process writes from now
// on. The processes of Runs are started without a standard input and
// without a terminal, so attach carries output only.
func (a *Agent) serveAttach(ctx context.Context, req tunnel.Request, st io.ReadWriteCloser) {
	fw := tunnel.NewFrameWriter(st)
	sv, _, err := a.lookupRun(req.Namespace, req.Run)
	if err != nil {
		_ = fw.Exit(-1, err)
		return
	}
	ch, cancel := sv.out.subscribe()
	defer cancel()
	closed := make(chan struct{})
	go func() {
		// Nothing is read but the end of the stream (or a detach).
		for {
			if _, _, err := tunnel.ReadFrame(st); err != nil {
				close(closed)
				return
			}
		}
	}()
	for {
		select {
		case p := <-ch:
			if fw.Frame(tunnel.FrameStdout, p) != nil {
				return
			}
		case <-closed:
			return
		case <-sv.done:
			_ = fw.Exit(0, nil)
			return
		case <-ctx.Done():
			return
		}
	}
}

// servePortForward connects the stream to a TCP port on this machine:
// most pods of uncontained Nodes share the machine's network (a jail
// inherits its addresses), so the pod's port is the machine's. A Pod with
// an address of its own (an illumos zone) is reached there instead.
func (a *Agent) servePortForward(ctx context.Context, req tunnel.Request, st io.ReadWriteCloser) {
	fw := tunnel.NewFrameWriter(st)
	if req.Port <= 0 || req.Port > 65535 {
		_ = fw.Exit(-1, fmt.Errorf("bad port %d", req.Port))
		return
	}
	var d net.Dialer
	var c net.Conn
	var err error
	hosts := []string{"127.0.0.1", "::1"}
	if req.Host != "" {
		hosts = []string{req.Host}
	}
	for _, host := range hosts {
		dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		c, err = d.DialContext(dctx, "tcp", net.JoinHostPort(host, strconv.Itoa(int(req.Port))))
		cancel()
		if err == nil {
			break
		}
	}
	if err != nil {
		_ = fw.Exit(-1, err)
		return
	}
	defer c.Close()
	if fw.Frame(tunnel.FrameReady, nil) != nil {
		return
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(c, st)
		if tc, ok := c.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	_, _ = io.Copy(st, c)
	_ = st.Close()
	wg.Wait()
}

func withoutEnv(env []string, name string) []string {
	var out []string
	for _, e := range env {
		if !strings.HasPrefix(e, name+"=") {
			out = append(out, e)
		}
	}
	return out
}

// processCommand starts argv as a plain process next to the Run: a
// program of the Run's image (an absolute path of the image, or a name
// at its top) comes from the Run's filesystem, any other from the host's
// PATH; the working directory is the Run's.
func processCommand(iso podIsolation, argv []string) *exec.Cmd {
	name := argv[0]
	if iso.Rootfs != "" {
		p := name
		if runtime.GOOS == "windows" && len(p) > 2 && p[1] == ':' {
			p = p[2:]
		}
		p = filepath.Join(iso.Rootfs, filepath.FromSlash(path.Clean("/"+strings.ReplaceAll(p, `\`, "/"))))
		cands := []string{p}
		if runtime.GOOS == "windows" && filepath.Ext(p) == "" {
			cands = append(cands, p+".exe")
		}
		for _, c := range cands {
			if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
				name = c
				break
			}
		}
	}
	cmd := exec.Command(name, argv[1:]...)
	cmd.Dir = iso.Dir
	setProcAttr(cmd)
	return cmd
}
