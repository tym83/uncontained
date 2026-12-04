//go:build linux && !android

package agent

import "os/exec"

// podCommand builds a command that runs inside a running Run's isolation.
func podCommand(iso podIsolation, argv []string) (*exec.Cmd, error) {
	if iso.Kind == "chroot" {
		return chrootCommand(iso, argv), nil
	}
	return processCommand(iso, argv), nil
}
