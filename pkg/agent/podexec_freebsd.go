package agent

import "os/exec"

// podCommand builds a command that runs inside a running Run's isolation:
// jexec(8) into its jail, which the image driver named after the Run.
// jexec starts the command in the jail's root with the environment given.
func podCommand(iso podIsolation, argv []string) (*exec.Cmd, error) {
	if iso.Kind == "jail" && iso.Jail != "" {
		cmd := &exec.Cmd{Path: "/usr/sbin/jexec", Args: append([]string{"jexec", iso.Jail}, argv...)}
		setProcAttr(cmd)
		return cmd, nil
	}
	return processCommand(iso, argv), nil
}
