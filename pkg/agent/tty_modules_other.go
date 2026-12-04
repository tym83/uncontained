//go:build unix && !illumos

package agent

import "os"

// pushTermModules: a pty is a terminal as it is on this system.
func pushTermModules(*os.File) error { return nil }
