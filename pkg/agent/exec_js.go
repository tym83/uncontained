//go:build js

package agent

import (
	"errors"
	"io"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
)

// A browser tab cannot start processes; it runs wasm only.
const execSupported = false

func startExec(spec api.RunSpec, out io.Writer) (process, error) {
	return nil, errors.New("exec is not supported in a browser")
}
