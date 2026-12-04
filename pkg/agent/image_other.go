//go:build !js && !(linux && !android)

package agent

import (
	"errors"
	"os/exec"
)

func isolation() string { return "process" }

func enterRootfs(*exec.Cmd, string, string, string) (func(), error) {
	return nil, errors.New("no chroot on this system")
}
