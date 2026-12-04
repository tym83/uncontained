package agent

import "os/exec"

// podCommand builds a command that runs inside a running Run's isolation:
// in its zone and filesystem, or chrooted into its root.
func podCommand(iso podIsolation, argv []string) (*exec.Cmd, error) {
	switch iso.Kind {
	case "zone":
		return zoneCommand(iso.Zone, iso.Run, argv), nil
	case "chroot":
		return chrootCommand(iso, argv), nil
	}
	return processCommand(iso, argv), nil
}
