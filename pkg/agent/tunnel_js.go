//go:build js

package agent

import "context"

// A browser tab runs no processes and opens no tunnel.
func (a *Agent) tunnelLoop(context.Context) {}
