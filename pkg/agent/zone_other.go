//go:build !illumos

package agent

import (
	"errors"
	"os/exec"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
)

// Zones exist on illumos only (zone_illumos.go).

var (
	DisableZones bool
	ZonePodCIDR  string
)

type zoneProc struct {
	zone, ip string
	cleanup  func()
	stop     func()
}

func enterZone(*exec.Cmd, string, string, string, string, api.RunSpec) (*zoneProc, error) {
	return nil, errors.New("no zones on this system")
}

func ZoneExec(string) error { return errors.New("no zones on this system") }

func ZoneEnter(string, []string) error { return errors.New("no zones on this system") }
