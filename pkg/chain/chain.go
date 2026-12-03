// Package chain lets other packages put handlers into the apiserver's
// request chain. A wrapper sees every request after authentication,
// authorization, audit and priority and fairness, and before the API
// mux; it may serve the request itself (e.g. proxy it to a module that
// serves resources the core does not have) or pass it on.
//
// Register wrappers from an init function in a package that
// cmd/uncontained-apiserver imports; they apply in registration order, the
// first registered being the outermost.
package chain

import (
	"net/http"
	"sync"
)

// Wrapper wraps the API handler.
type Wrapper func(next http.Handler) http.Handler

var (
	mu       sync.Mutex
	wrappers []Wrapper
)

// Register adds a wrapper.
func Register(w Wrapper) {
	mu.Lock()
	defer mu.Unlock()
	wrappers = append(wrappers, w)
}

// Wrap applies the registered wrappers to h.
func Wrap(h http.Handler) http.Handler {
	mu.Lock()
	defer mu.Unlock()
	for i := len(wrappers) - 1; i >= 0; i-- {
		h = wrappers[i](h)
	}
	return h
}

// Len reports how many wrappers are registered.
func Len() int {
	mu.Lock()
	defer mu.Unlock()
	return len(wrappers)
}
