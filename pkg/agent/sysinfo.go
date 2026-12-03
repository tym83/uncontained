package agent

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// SysInfo describes the machine.
type SysInfo struct {
	OS, Arch, Hostname, OSVersion string
	// Apps are "app:<name>@<major>" capabilities of installed applications.
	Apps []string
}

// Info collects SysInfo for this machine.
func Info() SysInfo {
	h, err := os.Hostname()
	if err != nil || h == "" {
		h = runtime.GOOS
	}
	return SysInfo{OS: runtime.GOOS, Arch: runtime.GOARCH, Hostname: h, OSVersion: strings.TrimSpace(osVersion()), Apps: discoverApps()}
}

func defaultStateDir() string {
	if d, err := os.UserCacheDir(); err == nil {
		return filepath.Join(d, "uncontained")
	}
	return filepath.Join(os.TempDir(), "uncontained")
}

// discoverApps is replaced per platform as app runners are added.
var discoverApps = func() []string { return nil }
