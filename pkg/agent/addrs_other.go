//go:build js || plan9

package agent

// addresses: Plan 9 and the browser report none.
func addresses() []string { return nil }
