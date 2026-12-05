//go:build !js

package agent

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
)

const execSupported = true

type execProcess struct {
	cmd  *exec.Cmd
	once sync.Once
	iso  podIsolation
}

func startExec(spec api.RunSpec, out io.Writer) (process, error) {
	argv := append(append([]string{}, spec.Command...), spec.Args...)
	cmd := exec.Command(argv[0], argv[1:]...)
	for _, e := range os.Environ() {
		// Plan 9 keeps rc functions in the environment as fn#name; handed
		// back to a new rc they are parsed again and fail.
		if !strings.HasPrefix(e, "fn#") {
			cmd.Env = append(cmd.Env, e)
		}
	}
	cmd.Env = append(cmd.Env, "UNCONTAINED_MACHINE="+spec.MachineName, "UNCONTAINED_OS="+spec.OS)
	for _, e := range spec.Env {
		cmd.Env = append(cmd.Env, e.Name+"="+e.Value)
	}
	cmd.Stdout, cmd.Stderr = out, out
	setProcAttr(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &execProcess{cmd: cmd, iso: podIsolation{Kind: "process", Env: cmd.Env}}, nil
}

func (p *execProcess) PID() int { return p.cmd.Process.Pid }

func (p *execProcess) Wait() (int, error) {
	err := p.cmd.Wait()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ee.ExitCode() == -1 {
			// killed by a signal: say which ("signal: bad system call")
			return -1, ee
		}
		return ee.ExitCode(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}

func (p *execProcess) Stop() { p.once.Do(func() { killTree(p.cmd) }) }

func (p *execProcess) Checkpoint() ([]byte, error) { return nil, nil }
