//go:build !js && !(linux && !android) && !freebsd && !illumos

package agent

import (
	"errors"
	"os/exec"
)

func isolation() string { return "process" }

func enterRootfs(*exec.Cmd, *podIsolation, string, string, string) (func(), error) {
	return nil, errors.New("no chroot on this system")
}
