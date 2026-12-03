//go:build !unix && !js

package agent

import "os/exec"

// Windows and Plan 9: kill the process itself.
func setProcAttr(cmd *exec.Cmd) {}

func killTree(cmd *exec.Cmd) { _ = cmd.Process.Kill() }
