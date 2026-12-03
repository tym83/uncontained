package agent

import (
	"context"
	"errors"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
)

// Driver is a way to run a Run on this machine: OS processes, wasm
// modules, installed applications, containers. Each driver reports the
// capabilities it brings (e.g. "exec", "wasm",
// "container:linux/arm64;isolation=vm") and the controller places Runs by
// them.
type Driver interface {
	Name() string
	// Capabilities is called at every heartbeat.
	Capabilities(a *Agent) []string
	// Accepts tells whether the driver runs this spec.
	Accepts(spec api.RunSpec) bool
	Start(ctx context.Context, s *supervisor, spec api.RunSpec, restore []byte) (process, error)
}

// drivers in order of preference; platform files may add more in init.
var drivers = []Driver{wasmDriver{}, execDriver{}}

// RegisterDriver adds a driver ahead of the built-in ones.
func RegisterDriver(d Driver) { drivers = append([]Driver{d}, drivers...) }

type execDriver struct{}

func (execDriver) Name() string { return "exec" }
func (execDriver) Capabilities(a *Agent) []string {
	if !execSupported || a.o.DisableExec {
		return nil
	}
	return []string{api.CapabilityExec}
}
func (execDriver) Accepts(spec api.RunSpec) bool {
	return spec.Wasm == nil && spec.App == nil && spec.Image == "" && len(spec.Command) > 0
}
func (execDriver) Start(ctx context.Context, s *supervisor, spec api.RunSpec, restore []byte) (process, error) {
	if !execSupported || s.a.o.DisableExec {
		return nil, errors.New("exec is not available on this machine")
	}
	return startExec(spec, s.out)
}

type wasmDriver struct{}

func (wasmDriver) Name() string                  { return "wasm" }
func (wasmDriver) Capabilities(*Agent) []string  { return []string{api.CapabilityWasm} }
func (wasmDriver) Accepts(spec api.RunSpec) bool { return spec.Wasm != nil }
func (wasmDriver) Start(ctx context.Context, s *supervisor, spec api.RunSpec, restore []byte) (process, error) {
	return s.startWasm(ctx, spec, restore)
}
