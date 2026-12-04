//go:build !js

package agent

import "io"

// ttyProc is the terminal side of a process started on a pseudo-terminal
// (a pty on Unix, a pseudo console on Windows): reading gives its output,
// writing types into it.
type ttyProc interface {
	io.ReadWriteCloser
	Resize(width, height uint16) error
	// Exited is called when the process has ended: the terminal then
	// delivers the rest of the output and an end of file.
	Exited()
}
