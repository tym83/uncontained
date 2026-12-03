// Package delegation lets the core apiserver hand individual resources of
// the legacy core group (/api/v1/pods, /api/v1/nodes, ...) to a remote API
// server, a removable "container module", while it keeps serving the rest
// of core/v1 (namespaces, secrets, configmaps, ...) itself.
//
// kube-aggregator routes whole group-versions only; the legacy group is the
// APIService "v1." and moving it would move all of /api. A
// ResourceDelegation object (uncontained.dev/v1alpha1, cluster-scoped) names
// a backend the way an APIService does (service namespace/name/port, CA
// bundle) and lists the resources it serves. The package wraps the API
// handler (pkg/chain): after authentication and authorization, requests for
// those resources, with every subresource, watches and upgrades (exec,
// attach, port-forward), are proxied to the backend with the user in
// front-proxy headers, the same way the aggregator proxies an APIService;
// /api and /api/v1 discovery and /openapi/v3/api/v1 merge the backend's
// resources in. See docs/resource-delegation.md.
package delegation

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync/atomic"

	"k8s.io/apiserver/pkg/endpoints/request"

	"github.com/tym83/uncontained/pkg/chain"
)

// the one delegator of the process, also used by TokenGetter.
var theDelegator = &delegator{}

func init() {
	d := theDelegator
	chain.Register(d.wrap)
	chain.OnStart(d.start)
}

// table is an immutable snapshot of the routing: resource name -> backend.
type table struct {
	routes   map[string]*backend
	backends []*backend
}

func (t *table) backendFor(resource string) *backend {
	if t == nil {
		return nil
	}
	b := t.routes[resource]
	if b == nil || !b.available.Load() {
		return nil
	}
	return b
}

// resourcesOf lists the resources routed to b, sorted.
func (t *table) resourcesOf(b *backend) []string {
	var out []string
	for r, bb := range t.routes {
		if bb == b {
			out = append(out, r)
		}
	}
	sort.Strings(out)
	return out
}

type delegator struct {
	current atomic.Pointer[table]
	issuer  atomic.Pointer[tokenIssuer]
	ctx     context.Context
}

func isCoreV1(info *request.RequestInfo) bool {
	return info.APIPrefix == "api" && info.APIGroup == "" && info.APIVersion == "v1"
}

func (d *delegator) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t := d.current.Load()
		if t == nil || len(t.routes) == 0 {
			next.ServeHTTP(w, r)
			return
		}
		info, ok := request.RequestInfoFrom(r.Context())
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		if info.IsResourceRequest {
			if !isCoreV1(info) {
				next.ServeHTTP(w, r)
				return
			}
			if b := t.backendFor(info.Resource); b != nil {
				b.proxy(w, r)
				return
			}
			// Namespaces and service accounts are the core's, but the
			// module's admission needs them before the first pod comes:
			// copy each new one synchronously (the mirror in
			// deploy/module/mirror keeps them in step afterwards).
			if info.Verb == "create" && info.Subresource == "" && (info.Resource == "namespaces" || info.Resource == "serviceaccounts") {
				if b := t.backendFor("pods"); b != nil {
					d.createThrough(w, r, next, b, info)
					return
				}
			}
			// The core issues service account tokens, but its TokenRequest
			// cannot see pods: verify the pod at the module, then bind the
			// token to nothing (docs/resource-delegation.md, "Tokens").
			if info.Resource == "serviceaccounts" && info.Subresource == "token" && info.Verb == "create" {
				if b := t.backendFor("pods"); b != nil {
					d.tokenRequest(w, r, next, b, info)
					return
				}
			}
			next.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodGet {
			switch strings.TrimSuffix(r.URL.Path, "/") {
			case "/api":
				if wantsAggregated(r) {
					d.aggregatedDiscovery(w, r, next, t)
					return
				}
			case "/api/v1":
				d.legacyDiscovery(w, r, next, t)
				return
			case "/openapi/v3":
				if acceptsJSON(r) {
					d.openAPIIndex(w, r, next, t)
					return
				}
			case "/openapi/v3/api/v1":
				if acceptsJSON(r) {
					d.openAPIV1(w, r, next, t)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}
