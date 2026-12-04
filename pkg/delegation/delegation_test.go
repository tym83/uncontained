package delegation

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/endpoints/request"
)

func testDelegator(t *testing.T, backendHandler http.HandlerFunc) (*delegator, *httptest.Server) {
	t.Helper()
	srv := httptest.NewTLSServer(backendHandler)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	b := &backend{name: "containers", base: u, rt: srv.Client().Transport, spec: spec{Version: "v1"}}
	b.available.Store(true)
	d := &delegator{}
	d.current.Store(&table{routes: map[string]*backend{"pods": b, "nodes": b}, backends: []*backend{b}})
	return d, srv
}

func serve(h http.Handler, path string, info *request.RequestInfo) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	ctx := request.WithRequestInfo(req.Context(), info)
	ctx = request.WithUser(ctx, &user.DefaultInfo{Name: "alice", Groups: []string{"devs", "system:authenticated"}})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

func TestProxiesDelegatedResources(t *testing.T) {
	var gotUser, gotPath string
	d, _ := testDelegator(t, func(w http.ResponseWriter, r *http.Request) {
		gotUser, gotPath = r.Header.Get("X-Remote-User"), r.URL.Path
		_, _ = w.Write([]byte(`{"kind":"PodList"}`))
	})
	local := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("local")) })
	h := d.wrap(local)

	rec := serve(h, "/api/v1/namespaces/default/pods/p/log", &request.RequestInfo{
		IsResourceRequest: true, APIPrefix: "api", APIVersion: "v1", Namespace: "default",
		Resource: "pods", Subresource: "log", Name: "p", Verb: "get",
	})
	if rec.Body.String() != `{"kind":"PodList"}` || gotUser != "alice" || gotPath != "/api/v1/namespaces/default/pods/p/log" {
		t.Fatalf("pods/log not proxied: body %q user %q path %q", rec.Body.String(), gotUser, gotPath)
	}
	rec = serve(h, "/api/v1/namespaces/default/configmaps", &request.RequestInfo{
		IsResourceRequest: true, APIPrefix: "api", APIVersion: "v1", Namespace: "default", Resource: "configmaps", Verb: "list",
	})
	if rec.Body.String() != "local" {
		t.Fatalf("configmaps must stay local, got %q", rec.Body.String())
	}
	rec = serve(h, "/apis/apps/v1/pods", &request.RequestInfo{
		IsResourceRequest: true, APIPrefix: "apis", APIGroup: "apps", APIVersion: "v1", Resource: "pods", Verb: "list",
	})
	if rec.Body.String() != "local" {
		t.Fatalf("other groups must stay local, got %q", rec.Body.String())
	}
}

func TestUnavailableBackendStaysLocal(t *testing.T) {
	d, _ := testDelegator(t, func(w http.ResponseWriter, r *http.Request) { t.Fatal("backend called") })
	d.current.Load().backends[0].available.Store(false)
	local := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) })
	rec := serve(d.wrap(local), "/api/v1/pods", &request.RequestInfo{
		IsResourceRequest: true, APIPrefix: "api", APIVersion: "v1", Resource: "pods", Verb: "list",
	})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d", rec.Code)
	}
}

func TestLegacyDiscoveryMerge(t *testing.T) {
	d, _ := testDelegator(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(metav1.APIResourceList{GroupVersion: "v1", APIResources: []metav1.APIResource{
			{Name: "pods", Namespaced: true, Kind: "Pod"},
			{Name: "pods/log", Namespaced: true, Kind: "Pod"},
			{Name: "configmaps", Namespaced: true, Kind: "ConfigMap"},
			{Name: "services", Namespaced: true, Kind: "Service"},
		}})
	})
	local := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(metav1.APIResourceList{GroupVersion: "v1", APIResources: []metav1.APIResource{
			{Name: "configmaps", Namespaced: true, Kind: "ConfigMap", ShortNames: []string{"cm"}},
			{Name: "namespaces", Kind: "Namespace"},
		}})
	})
	rec := serve(d.wrap(local), "/api/v1", &request.RequestInfo{Path: "/api/v1", Verb: "get"})
	var got metav1.APIResourceList
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err, rec.Body.String())
	}
	var names []string
	for _, r := range got.APIResources {
		names = append(names, r.Name)
		if r.Name == "configmaps" && len(r.ShortNames) == 0 {
			t.Fatal("the core's own configmaps entry must win")
		}
	}
	want := []string{"configmaps", "namespaces", "pods", "pods/log"}
	if len(names) != len(want) {
		t.Fatalf("got %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("got %v, want %v", names, want)
		}
	}
}

func TestGroupResourceDelegation(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/apis/certificates.k8s.io/v1" {
			_ = json.NewEncoder(w).Encode(metav1.APIResourceList{GroupVersion: "certificates.k8s.io/v1", APIResources: []metav1.APIResource{
				{Name: "podcertificaterequests", Namespaced: true, Kind: "PodCertificateRequest"},
				{Name: "certificatesigningrequests", Kind: "CertificateSigningRequest"},
			}})
			return
		}
		_, _ = w.Write([]byte("module " + r.URL.Path))
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	b := &backend{name: "pcr", base: u, rt: srv.Client().Transport, spec: spec{Group: "certificates.k8s.io", Version: "v1"}}
	b.available.Store(true)
	d := &delegator{}
	d.current.Store(&table{routes: map[string]*backend{"certificates.k8s.io/v1/podcertificaterequests": b}, backends: []*backend{b}})
	local := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/apis/certificates.k8s.io/v1" {
			_ = json.NewEncoder(w).Encode(metav1.APIResourceList{GroupVersion: "certificates.k8s.io/v1", APIResources: []metav1.APIResource{
				{Name: "certificatesigningrequests", Kind: "CertificateSigningRequest", ShortNames: []string{"csr"}},
			}})
			return
		}
		_, _ = w.Write([]byte("local"))
	})
	h := d.wrap(local)
	rec := serve(h, "/apis/certificates.k8s.io/v1/namespaces/a/podcertificaterequests", &request.RequestInfo{
		IsResourceRequest: true, APIPrefix: "apis", APIGroup: "certificates.k8s.io", APIVersion: "v1", Resource: "podcertificaterequests", Verb: "list",
	})
	if rec.Body.String() != "module /apis/certificates.k8s.io/v1/namespaces/a/podcertificaterequests" {
		t.Fatalf("not proxied: %q", rec.Body.String())
	}
	rec = serve(h, "/apis/certificates.k8s.io/v1/certificatesigningrequests", &request.RequestInfo{
		IsResourceRequest: true, APIPrefix: "apis", APIGroup: "certificates.k8s.io", APIVersion: "v1", Resource: "certificatesigningrequests", Verb: "list",
	})
	if rec.Body.String() != "local" {
		t.Fatalf("CSRs must stay local, got %q", rec.Body.String())
	}
	rec = serve(h, "/apis/certificates.k8s.io/v1", &request.RequestInfo{Path: "/apis/certificates.k8s.io/v1", Verb: "get"})
	var got metav1.APIResourceList
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err, rec.Body.String())
	}
	if len(got.APIResources) != 2 || got.APIResources[0].Name != "certificatesigningrequests" || len(got.APIResources[0].ShortNames) == 0 ||
		got.APIResources[1].Name != "podcertificaterequests" {
		t.Fatalf("discovery not merged: %+v", got.APIResources)
	}
}
