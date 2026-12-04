package nodeprovider

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hashicorp/yamux"
	authzv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
	"github.com/tym83/uncontained/pkg/tunnel"
)

// TunnelOptions configure the endpoint that agents' tunnels reach through
// the core's aggregator (see pkg/tunnel).
type TunnelOptions struct {
	// Port of the endpoint; 0 turns tunnels off.
	Port int
	// RequestHeaderCAFile is the CA of the core's front-proxy client
	// certificate, AllowedNames the common names accepted from it: only
	// the core may tell the provider who the agent is.
	RequestHeaderCAFile string
	AllowedNames        []string
	// Service is where the core finds the endpoint ("<namespace>/<name>",
	// resolved as <name>.<namespace>.svc:<Port>): the provider registers
	// the APIService of tunnel.uncontained.dev pointing there, trusting
	// the endpoint's serving certificate (or its CA, CAFile).
	Service string
	CAFile  string
}

// tunnels holds the open sessions, one per machine.
type tunnels struct {
	mu       sync.Mutex
	sessions map[string]*yamux.Session
}

func (t *tunnels) get(machine string) *yamux.Session {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.sessions[machine]
	if s != nil && s.IsClosed() {
		delete(t.sessions, machine)
		return nil
	}
	return s
}

func (t *tunnels) put(machine string, s *yamux.Session) {
	t.mu.Lock()
	old := t.sessions[machine]
	t.sessions[machine] = s
	t.mu.Unlock()
	if old != nil {
		old.Close()
	}
}

func (t *tunnels) drop(machine string, s *yamux.Session) {
	t.mu.Lock()
	if t.sessions[machine] == s {
		delete(t.sessions, machine)
	}
	t.mu.Unlock()
}

// ServeTunnels serves the tunnel endpoint and the discovery of its group
// until ctx is done.
func (p *Provider) ServeTunnels(ctx context.Context, so ServerOptions, to TunnelOptions) error {
	if to.Port == 0 {
		return nil
	}
	if to.RequestHeaderCAFile == "" {
		return fmt.Errorf("tunnels need the front-proxy CA (-requestheader-client-ca-file)")
	}
	b, err := os.ReadFile(to.RequestHeaderCAFile)
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(b) {
		return fmt.Errorf("no certificates in %s", to.RequestHeaderCAFile)
	}
	cert, err := p.servingCert(so)
	if err != nil {
		return err
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert},
		ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert}
	allowed := to.AllowedNames
	if len(allowed) == 0 {
		allowed = []string{"front-proxy-client"}
	}
	gv := "/apis/" + tunnel.Group + "/" + tunnel.Version
	mux := http.NewServeMux()
	mux.HandleFunc("GET /apis", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, metav1.APIGroupList{TypeMeta: metav1.TypeMeta{Kind: "APIGroupList", APIVersion: "v1"}, Groups: []metav1.APIGroup{tunnelGroup()}})
	})
	mux.HandleFunc("GET /apis/"+tunnel.Group, func(w http.ResponseWriter, _ *http.Request) {
		g := tunnelGroup()
		g.TypeMeta = metav1.TypeMeta{Kind: "APIGroup", APIVersion: "v1"}
		writeJSON(w, g)
	})
	mux.HandleFunc("GET "+gv, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, metav1.APIResourceList{TypeMeta: metav1.TypeMeta{Kind: "APIResourceList", APIVersion: "v1"},
			GroupVersion: tunnel.Group + "/" + tunnel.Version,
			APIResources: []metav1.APIResource{{Name: "machines/proxy", Kind: "Machine", Verbs: []string{"get"}}}})
	})
	// The aggregator downloads every APIService's OpenAPI; there are no
	// object types here.
	mux.HandleFunc("GET /openapi/v2", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"swagger": "2.0", "info": map[string]any{"title": tunnel.Group, "version": tunnel.Version}, "paths": map[string]any{}})
	})
	mux.HandleFunc("GET /openapi/v3", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"paths": map[string]any{}})
	})
	mux.HandleFunc(gv+"/machines/{name}/proxy", func(w http.ResponseWriter, r *http.Request) {
		p.acceptTunnel(w, r, allowed)
	})
	srv := &http.Server{Addr: net.JoinHostPort("", strconv.Itoa(to.Port)), Handler: mux, TLSConfig: cfg}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if to.Service != "" {
		go p.registerTunnelAPI(ctx, to, cert)
	}
	p.o.Logf("tunnel endpoint on :%d", to.Port)
	err = srv.ListenAndServeTLS("", "")
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

func tunnelGroup() metav1.APIGroup {
	v := metav1.GroupVersionForDiscovery{GroupVersion: tunnel.Group + "/" + tunnel.Version, Version: tunnel.Version}
	return metav1.APIGroup{Name: tunnel.Group, Versions: []metav1.GroupVersionForDiscovery{v}, PreferredVersion: v}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// acceptTunnel takes an agent's WebSocket that the core forwarded. The
// core authenticated the agent; the provider lets a machine's tunnel in
// only from an identity that may write that Machine's status (its own
// ServiceAccount, or the user bound to it at join).
func (p *Provider) acceptTunnel(w http.ResponseWriter, r *http.Request, allowed []string) {
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || !slices.Contains(allowed, r.TLS.VerifiedChains[0][0].Subject.CommonName) {
		http.Error(w, "only the core's front proxy may open tunnels", http.StatusForbidden)
		return
	}
	machine := r.PathValue("name")
	user := r.Header.Get("X-Remote-User")
	if user == "" {
		http.Error(w, "no user", http.StatusUnauthorized)
		return
	}
	extra := map[string]authzv1.ExtraValue{}
	for k, v := range r.Header {
		if rest, ok := strings.CutPrefix(k, "X-Remote-Extra-"); ok {
			key, err := url.PathUnescape(rest)
			if err != nil {
				key = rest
			}
			extra[strings.ToLower(key)] = v
		}
	}
	sar := &authzv1.SubjectAccessReview{Spec: authzv1.SubjectAccessReviewSpec{
		User: user, UID: r.Header.Get("X-Remote-Uid"), Groups: r.Header.Values("X-Remote-Group"), Extra: extra,
		ResourceAttributes: &authzv1.ResourceAttributes{Group: api.Group, Resource: "machines", Subresource: "status", Name: machine, Verb: "update"},
	}}
	res, err := p.kc.AuthorizationV1().SubjectAccessReviews().Create(r.Context(), sar, metav1.CreateOptions{})
	if err != nil {
		http.Error(w, "authorization: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if !res.Status.Allowed {
		p.o.Logf("tunnel for machine %s refused to %s", machine, user)
		http.Error(w, fmt.Sprintf("%s may not carry the tunnel of machine %s", user, machine), http.StatusForbidden)
		return
	}
	up := websocket.Upgrader{ReadBufferSize: 32 << 10, WriteBufferSize: 32 << 10, CheckOrigin: func(*http.Request) bool { return true }}
	ws, err := up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	sess, err := yamux.Client(tunnel.Conn(ws), tunnel.YamuxConfig())
	if err != nil {
		ws.Close()
		return
	}
	p.tun.put(machine, sess)
	p.o.Logf("tunnel of machine %s open (%s)", machine, user)
	<-sess.CloseChan()
	p.tun.drop(machine, sess)
	p.o.Logf("tunnel of machine %s closed", machine)
}

var apiServicesGVR = schema.GroupVersionResource{Group: "apiregistration.k8s.io", Version: "v1", Resource: "apiservices"}

// registerTunnelAPI keeps the APIService that routes tunnel.uncontained.dev
// to this provider.
func (p *Provider) registerTunnelAPI(ctx context.Context, to TunnelOptions, cert tls.Certificate) {
	ns, name, ok := strings.Cut(to.Service, "/")
	if !ok {
		p.o.Logf("-tunnel-service %q: want <namespace>/<name>", to.Service)
		return
	}
	var ca []byte
	if to.CAFile != "" {
		b, err := os.ReadFile(to.CAFile)
		if err != nil {
			p.o.Logf("tunnel CA: %v", err)
			return
		}
		ca = b
	} else {
		ca = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[len(cert.Certificate)-1]})
	}
	as := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiregistration.k8s.io/v1", "kind": "APIService",
		"metadata": map[string]any{"name": tunnel.Version + "." + tunnel.Group, "annotations": map[string]any{AnnotationManaged: ManagerName}},
		"spec": map[string]any{
			"group": tunnel.Group, "version": tunnel.Version,
			"service":              map[string]any{"namespace": ns, "name": name, "port": int64(to.Port)},
			"caBundle":             ca,
			"groupPriorityMinimum": int64(1000), "versionPriority": int64(15),
		},
	}}
	if b, err := json.Marshal(as.Object); err == nil {
		_ = json.Unmarshal(b, &as.Object) // caBundle as base64, like the API
	}
	for {
		cur, err := p.dyn.Resource(apiServicesGVR).Get(ctx, as.GetName(), metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			_, err = p.dyn.Resource(apiServicesGVR).Create(ctx, as, metav1.CreateOptions{})
		case err == nil:
			as.SetResourceVersion(cur.GetResourceVersion())
			_, err = p.dyn.Resource(apiServicesGVR).Update(ctx, as, metav1.UpdateOptions{})
		}
		if err == nil {
			p.o.Logf("APIService %s -> %s.%s.svc:%d", as.GetName(), name, ns, to.Port)
			return
		}
		p.o.Logf("APIService %s: %v", as.GetName(), err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}
