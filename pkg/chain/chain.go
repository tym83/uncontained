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
	"context"
	"net/http"
	"sync"

	"k8s.io/client-go/rest"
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

// Start is what a start hook gets once the apiserver serves: a loopback
// client configuration (privileged, through the full chain) and the
// front-proxy client certificate the aggregator presents to remote
// servers (--proxy-client-cert-file, --proxy-client-key-file; empty when
// not set).
//
// ServiceAccountIssuer, ServiceAccountSigningKeyFile and APIAudiences are
// the apiserver's --service-account-issuer (the first),
// --service-account-signing-key-file and --api-audiences (defaulting to
// the issuers), for hooks that issue service account tokens.
type Start struct {
	Loopback                        *rest.Config
	ProxyClientCert, ProxyClientKey string

	ServiceAccountIssuer         string
	ServiceAccountSigningKeyFile string
	APIAudiences                 []string
}

// StartHook runs after the apiserver starts serving; it must not block.
type StartHook func(ctx context.Context, s Start) error

var hooks []StartHook

// OnStart registers a start hook (from an init function, like Register).
func OnStart(h StartHook) {
	mu.Lock()
	defer mu.Unlock()
	hooks = append(hooks, h)
}

// Started runs the registered start hooks in registration order.
func Started(ctx context.Context, s Start) error {
	mu.Lock()
	hs := append([]StartHook(nil), hooks...)
	mu.Unlock()
	for _, h := range hs {
		if err := h(ctx, s); err != nil {
			return err
		}
	}
	return nil
}
