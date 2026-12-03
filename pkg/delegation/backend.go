package delegation

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"sync/atomic"
	"time"

	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/util/proxy"
	"k8s.io/apiserver/pkg/endpoints/handlers/responsewriters"
	"k8s.io/apiserver/pkg/endpoints/request"
	utilflowcontrol "k8s.io/apiserver/pkg/util/flowcontrol"
	proxyutil "k8s.io/apiserver/pkg/util/proxy"
	"k8s.io/client-go/transport"
	"k8s.io/klog/v2"
)

// service is where a backend lives, resolved like an APIService's service:
// https://<name>.<namespace>.svc:<port>.
type service struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Port      int32  `json:"port,omitempty"`
}

type spec struct {
	Group                 string   `json:"group,omitempty"`
	Version               string   `json:"version"`
	Resources             []string `json:"resources"`
	Service               service  `json:"service"`
	CABundle              []byte   `json:"caBundle,omitempty"`
	InsecureSkipTLSVerify bool     `json:"insecureSkipTLSVerify,omitempty"`
}

// backend is one ResourceDelegation's remote server.
type backend struct {
	name      string // the ResourceDelegation's name
	spec      spec
	base      *url.URL
	rt        http.RoundTripper // TLS with the front-proxy client certificate
	available atomic.Bool

	disc atomic.Pointer[discoveryCache]
}

func newBackend(name string, s spec, clientCert, clientKey string) (*backend, error) {
	if s.Version == "" || (s.Group == "" && s.Version != "v1") {
		return nil, fmt.Errorf("cannot delegate resources of %q/%q", s.Group, s.Version)
	}
	port := s.Service.Port
	if port == 0 {
		port = 443
	}
	host := s.Service.Name + "." + s.Service.Namespace + ".svc"
	cfg := &transport.Config{TLS: transport.TLSConfig{
		CAData:     s.CABundle,
		CertFile:   clientCert,
		KeyFile:    clientKey,
		ServerName: host,
		Insecure:   s.InsecureSkipTLSVerify,
	}}
	rt, err := transport.New(cfg)
	if err != nil {
		return nil, err
	}
	return &backend{
		name: name,
		spec: s,
		base: &url.URL{Scheme: "https", Host: host + ":" + strconv.Itoa(int(port))},
		rt:   rt,
	}, nil
}

// gvPath is the discovery path of the backend's group-version: /api/v1 or
// /apis/<group>/<version>.
func (s spec) gvPath() string {
	if s.Group == "" {
		return "/api/" + s.Version
	}
	return "/apis/" + s.Group + "/" + s.Version
}

// same reports whether b already serves s (so a resync keeps its state).
func (b *backend) same(s spec) bool {
	return b.spec.Group == s.Group && b.spec.Version == s.Version && b.spec.Service == s.Service && string(b.spec.CABundle) == string(s.CABundle) &&
		b.spec.InsecureSkipTLSVerify == s.InsecureSkipTLSVerify
}

// proxy forwards the request to the backend as the aggregator forwards a
// request to an APIService: the authenticated user travels in the
// X-Remote-User/-Group/-Extra headers of a front-proxy client certificate.
func (b *backend) proxy(w http.ResponseWriter, r *http.Request) {
	user, ok := request.UserFrom(r.Context())
	if !ok {
		responsewriters.InternalError(w, r, fmt.Errorf("no user in the request"))
		return
	}
	loc := *b.base
	loc.Path = r.URL.Path
	loc.RawQuery = r.URL.RawQuery
	newReq, cancel := proxyutil.NewRequestForProxy(&loc, r)
	defer cancel()

	upgrade := httpstream.IsUpgradeRequest(r)
	rt := transport.NewAuthProxyRoundTripper(user.GetName(), user.GetUID(), user.GetGroups(), user.GetExtra(), b.rt)
	if upgrade {
		// The upgrade path dials directly and does not use rt.
		transport.SetAuthProxyHeaders(newReq, user.GetName(), user.GetUID(), user.GetGroups(), user.GetExtra())
	}
	// No rewriting transport: the module rewrites links and redirects of
	// pod and service proxies for the path the client used; rewriting
	// them again here would put the module's address into them.
	h := proxy.NewUpgradeAwareHandler(&loc, rt, false, upgrade, &responder{w: w})
	utilflowcontrol.RequestDelegated(r.Context())
	h.ServeHTTP(w, newReq)
}

// client returns an HTTP client that talks to the backend as the given
// identity.
func (b *backend) client(user string, groups []string, timeout time.Duration) *http.Client {
	return &http.Client{
		Transport: transport.NewAuthProxyRoundTripper(user, "", groups, nil, b.rt),
		Timeout:   timeout,
	}
}

type responder struct{ w http.ResponseWriter }

func (r *responder) Error(_ http.ResponseWriter, req *http.Request, err error) {
	klog.V(2).InfoS("delegation proxy error", "path", req.URL.Path, "err", err)
	http.Error(r.w, err.Error(), http.StatusServiceUnavailable)
}
