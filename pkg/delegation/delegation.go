// Package delegation lets the core apiserver hand individual resources of
// a group-version it serves, above all the legacy core group
// (/api/v1/pods, /api/v1/nodes, ...), to a remote API server, a removable "container module", while it keeps serving the rest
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

// table is an immutable snapshot of the routing: route key -> backend.
type table struct {
	routes   map[string]*backend
	backends []*backend
}

// routeKey is the resource name for the legacy group ("pods") and
// group/version/resource otherwise.
func routeKey(group, version, resource string) string {
	if group == "" {
		return resource
	}
	return group + "/" + version + "/" + resource
}

// backendFor returns the available backend of a resource of core/v1.
func (t *table) backendFor(resource string) *backend {
	return t.backendForGVR("", "v1", resource)
}

func (t *table) backendForGVR(group, version, resource string) *backend {
	if t == nil {
		return nil
	}
	b := t.routes[routeKey(group, version, resource)]
	if b == nil || !b.available.Load() {
		return nil
	}
	return b
}

// resourcesOf lists the resource names routed to b, sorted.
func (t *table) resourcesOf(b *backend) []string {
	var out []string
	prefix := ""
	if b.spec.Group != "" {
		prefix = b.spec.Group + "/" + b.spec.Version + "/"
	}
	for r, bb := range t.routes {
		if bb == b {
			out = append(out, strings.TrimPrefix(r, prefix))
		}
	}
	sort.Strings(out)
	return out
}

// gvDelegated reports whether some backend serves resources of the
// group-version whose discovery path is p (/api/v1, /apis/g/v).
func (t *table) gvDelegated(p string) (group, version string, ok bool) {
	for _, b := range t.backends {
		if b.spec.gvPath() == p {
			return b.spec.Group, b.spec.Version, true
		}
	}
	return "", "", false
}

type delegator struct {
	current atomic.Pointer[table]
	issuer  atomic.Pointer[tokenIssuer]
	ctx     context.Context
}

func isCoreV1(info *request.RequestInfo) bool {
	return info.APIPrefix == "api" && info.APIGroup == "" && info.APIVersion == "v1"
}

func delegable(info *request.RequestInfo) bool {
	return isCoreV1(info) || info.APIPrefix == "apis" && info.APIGroup != ""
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
			if !delegable(info) {
				next.ServeHTTP(w, r)
				return
			}
			if b := t.backendForGVR(info.APIGroup, info.APIVersion, info.Resource); b != nil {
				if info.Resource == "podcertificaterequests" && info.Subresource == "" && info.Verb == "create" {
					d.pcrCreate(w, r, b, info)
					return
				}
				b.proxy(w, r)
				return
			}
			if !isCoreV1(info) {
				next.ServeHTTP(w, r)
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
			p := strings.TrimSuffix(r.URL.Path, "/")
			switch {
			case p == "/api" || p == "/apis":
				if wantsAggregated(r) {
					d.aggregatedDiscovery(w, r, next, t, p)
					return
				}
			case p == "/openapi/v3":
				if acceptsJSON(r) {
					d.openAPIIndex(w, r, next, t)
					return
				}
			case strings.HasPrefix(p, "/openapi/v3/"):
				if _, _, ok := t.gvDelegated(strings.TrimPrefix(p, "/openapi/v3")); ok && acceptsJSON(r) {
					d.openAPIGV(w, r, next, t, strings.TrimPrefix(p, "/openapi/v3/"))
					return
				}
			default:
				if g, v, ok := t.gvDelegated(p); ok {
					d.gvDiscovery(w, r, next, t, p, g, v)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}
