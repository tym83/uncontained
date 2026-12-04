//go:build !js && !unix && !windows

package agent

import (
	"errors"
	"os/exec"
)

// Plan 9 has no pseudo-terminals in the Unix sense.
func startTTY(*exec.Cmd, uint16, uint16) (ttyProc, error) {
	return nil, errors.New("no terminals on this system: use exec without -t")
}
