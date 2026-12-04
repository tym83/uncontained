//go:build !js && !(linux && !android) && !illumos && !freebsd

package agent

import "os/exec"

// podCommand builds a command next to a running Run: on systems where the
// image driver runs plain processes, a plain process in the Run's
// directory, with the Run's environment.
func podCommand(iso podIsolation, argv []string) (*exec.Cmd, error) {
	return processCommand(iso, argv), nil
}
