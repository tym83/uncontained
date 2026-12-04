package delegation

import (
	"crypto/sha512"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"time"

	apidiscoveryv2 "k8s.io/api/apidiscovery/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/klog/v2"
)

const (
	aggregatedJSON = "application/json;g=apidiscovery.k8s.io;v=v2;as=APIGroupDiscoveryList"
	// The identity the core uses for its own reads of a backend's
	// discovery and OpenAPI: any authenticated user may read them.
	discoveryUser = "system:uncontained:delegation"
	cacheTTL      = 10 * time.Second
)

func wantsAggregated(r *http.Request) bool {
	a := r.Header.Get("Accept")
	return strings.Contains(a, "g=apidiscovery.k8s.io") && strings.Contains(a, "v=v2;") ||
		strings.Contains(a, "g=apidiscovery.k8s.io") && strings.HasSuffix(a, "v=v2")
}

func acceptsJSON(r *http.Request) bool {
	a := r.Header.Get("Accept")
	return a == "" || strings.Contains(a, "application/json") || strings.Contains(a, "*/*")
}

// discoveryCache keeps a backend's documents for a few seconds: discovery
// is read often and the core should not add a round trip to each read.
type discoveryCache struct {
	mu   sync.Mutex
	docs map[string]cached
}

type cached struct {
	body []byte
	at   time.Time
}

// fetch GETs path from the backend with the given Accept, cached.
func (b *backend) fetch(path, accept string) ([]byte, error) {
	c := b.disc.Load()
	if c == nil {
		b.disc.CompareAndSwap(nil, &discoveryCache{docs: map[string]cached{}})
		c = b.disc.Load()
	}
	key := path + "|" + accept
	c.mu.Lock()
	if e, ok := c.docs[key]; ok && time.Since(e.at) < cacheTTL {
		c.mu.Unlock()
		return e.body, nil
	}
	c.mu.Unlock()
	u := *b.base
	u.Path = path
	req, _ := http.NewRequest(http.MethodGet, u.String(), nil)
	req.Header.Set("Accept", accept)
	resp, err := b.client(discoveryUser, []string{"system:authenticated"}, 5*time.Second).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", path, resp.Status)
	}
	c.mu.Lock()
	c.docs[key] = cached{body: body, at: time.Now()}
	c.mu.Unlock()
	return body, nil
}

// local runs the request through the core's own handler with another path
// and Accept, and returns the response.
func local(next http.Handler, r *http.Request, path, accept string) *httptest.ResponseRecorder {
	return localGet(next, r, path, accept, nil)
}

// localGet is local with a GET and, for a resource, its own RequestInfo
// (the handlers read the verb and the resource from the context).
func localGet(next http.Handler, r *http.Request, path, accept string, info *request.RequestInfo) *httptest.ResponseRecorder {
	ctx := r.Context()
	if info != nil {
		ctx = request.WithRequestInfo(ctx, info)
	}
	req := r.Clone(ctx)
	req.Method = http.MethodGet
	req.Body = http.NoBody
	req.ContentLength = 0
	req.Header.Del("Content-Type")
	req.URL.Path = path
	req.URL.RawQuery = ""
	req.RequestURI = path
	req.Header.Set("Accept", accept)
	req.Header.Del("If-None-Match")
	rec := httptest.NewRecorder()
	next.ServeHTTP(rec, req)
	return rec
}

func baseResource(name string) string {
	if i := strings.IndexByte(name, '/'); i >= 0 {
		return name[:i]
	}
	return name
}

// writeMerged writes body with an ETag and answers 304 to a matching
// If-None-Match, as the discovery endpoints do.
func writeMerged(w http.ResponseWriter, r *http.Request, contentType string, body []byte) {
	sum := sha512.Sum512(body)
	etag := fmt.Sprintf("%q", fmt.Sprintf("%X", sum[:16]))
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-cache, private")
	w.Header().Set("Vary", "Accept")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// aggregatedDiscovery serves /api or /apis (apidiscovery.k8s.io/v2): the
// core's document with the delegated resources of each backend's
// group-version added.
func (d *delegator) aggregatedDiscovery(w http.ResponseWriter, r *http.Request, next http.Handler, t *table, path string) {
	rec := local(next, r, path, aggregatedJSON)
	var doc apidiscoveryv2.APIGroupDiscoveryList
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &doc) != nil || len(doc.Items) == 0 {
		next.ServeHTTP(w, r)
		return
	}
	changed := false
	for _, b := range t.backends {
		if !b.available.Load() || (b.spec.Group == "") != (path == "/api") {
			continue
		}
		body, err := b.fetch(path, aggregatedJSON)
		var remote apidiscoveryv2.APIGroupDiscoveryList
		if err == nil {
			err = json.Unmarshal(body, &remote)
		}
		if err != nil {
			klog.V(2).InfoS("delegation: backend discovery", "backend", b.name, "err", err)
			continue
		}
		mine := setOf(t.resourcesOf(b))
		for _, rg := range remote.Items {
			if rg.Name != b.spec.Group {
				continue
			}
			for _, rv := range rg.Versions {
				if rv.Version != b.spec.Version {
					continue
				}
				for gi := range doc.Items {
					if doc.Items[gi].Name != b.spec.Group {
						continue
					}
					for vi := range doc.Items[gi].Versions {
						lv := &doc.Items[gi].Versions[vi]
						if lv.Version != b.spec.Version {
							continue
						}
						have := map[string]bool{}
						for _, res := range lv.Resources {
							have[res.Resource] = true
						}
						for _, res := range rv.Resources {
							if mine[res.Resource] && !have[res.Resource] {
								lv.Resources = append(lv.Resources, res)
								changed = true
							}
						}
						sort.Slice(lv.Resources, func(i, j int) bool { return lv.Resources[i].Resource < lv.Resources[j].Resource })
					}
				}
			}
		}
	}
	if !changed {
		writeMerged(w, r, aggregatedJSON, rec.Body.Bytes())
		return
	}
	out, err := json.Marshal(doc)
	if err != nil {
		next.ServeHTTP(w, r)
		return
	}
	writeMerged(w, r, aggregatedJSON, out)
}

// gvDiscovery serves /api/v1 or /apis/<group>/<version> (an
// APIResourceList) merged the same way, subresources included.
func (d *delegator) gvDiscovery(w http.ResponseWriter, r *http.Request, next http.Handler, t *table, path, group, version string) {
	rec := local(next, r, path, "application/json")
	var doc metav1.APIResourceList
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &doc) != nil {
		next.ServeHTTP(w, r)
		return
	}
	have := map[string]bool{}
	for _, res := range doc.APIResources {
		have[res.Name] = true
	}
	for _, b := range t.backends {
		if !b.available.Load() || b.spec.Group != group || b.spec.Version != version {
			continue
		}
		body, err := b.fetch(path, "application/json")
		var remote metav1.APIResourceList
		if err == nil {
			err = json.Unmarshal(body, &remote)
		}
		if err != nil {
			klog.V(2).InfoS("delegation: backend discovery", "backend", b.name, "err", err)
			continue
		}
		mine := setOf(t.resourcesOf(b))
		for _, res := range remote.APIResources {
			if mine[baseResource(res.Name)] && !have[res.Name] {
				doc.APIResources = append(doc.APIResources, res)
				have[res.Name] = true
			}
		}
	}
	sort.SliceStable(doc.APIResources, func(i, j int) bool { return doc.APIResources[i].Name < doc.APIResources[j].Name })
	if doc.Kind == "" {
		doc.Kind, doc.APIVersion = "APIResourceList", "v1"
	}
	out, err := json.Marshal(doc)
	if err != nil {
		next.ServeHTTP(w, r)
		return
	}
	writeMerged(w, r, "application/json", out)
}

// mergedOpenAPI returns the core's /openapi/v3/<rel> (rel is api/v1 or
// apis/<group>/<version>) with the backends' paths and schemas added (the
// core's own win).
func (d *delegator) mergedOpenAPI(r *http.Request, next http.Handler, t *table, rel string) ([]byte, bool) {
	rec := local(next, r, "/openapi/v3/"+rel, "application/json")
	if rec.Code != http.StatusOK {
		return nil, false
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(rec.Body.Bytes(), &doc) != nil {
		return nil, false
	}
	paths := map[string]json.RawMessage{}
	_ = json.Unmarshal(doc["paths"], &paths)
	var comps map[string]json.RawMessage
	_ = json.Unmarshal(doc["components"], &comps)
	if comps == nil {
		comps = map[string]json.RawMessage{}
	}
	schemas := map[string]json.RawMessage{}
	_ = json.Unmarshal(comps["schemas"], &schemas)
	changed := false
	for _, b := range t.backends {
		if !b.available.Load() || strings.TrimPrefix(b.spec.gvPath(), "/") != rel {
			continue
		}
		body, err := b.fetch("/openapi/v3/"+rel, "application/json")
		if err != nil {
			klog.V(2).InfoS("delegation: backend openapi", "backend", b.name, "err", err)
			continue
		}
		var rdoc struct {
			Paths      map[string]json.RawMessage `json:"paths"`
			Components struct {
				Schemas map[string]json.RawMessage `json:"schemas"`
			} `json:"components"`
		}
		if json.Unmarshal(body, &rdoc) != nil {
			continue
		}
		for k, v := range rdoc.Paths {
			if _, ok := paths[k]; !ok {
				paths[k] = v
				changed = true
			}
		}
		for k, v := range rdoc.Components.Schemas {
			if _, ok := schemas[k]; !ok {
				schemas[k] = v
				changed = true
			}
		}
	}
	if !changed {
		return rec.Body.Bytes(), true
	}
	doc["paths"], _ = json.Marshal(paths)
	comps["schemas"], _ = json.Marshal(schemas)
	doc["components"], _ = json.Marshal(comps)
	out, err := json.Marshal(doc)
	if err != nil {
		return nil, false
	}
	return out, true
}

func (d *delegator) openAPIGV(w http.ResponseWriter, r *http.Request, next http.Handler, t *table, rel string) {
	out, ok := d.mergedOpenAPI(r, next, t, rel)
	if !ok {
		next.ServeHTTP(w, r)
		return
	}
	writeMerged(w, r, "application/json", out)
}

// openAPIIndex serves /openapi/v3 with the hashes of the merged documents,
// so that clients that cache by hash fetch them again when the module
// comes or goes.
func (d *delegator) openAPIIndex(w http.ResponseWriter, r *http.Request, next http.Handler, t *table) {
	rec := local(next, r, "/openapi/v3", "application/json")
	var idx struct {
		Paths map[string]struct {
			ServerRelativeURL string `json:"serverRelativeURL"`
		} `json:"paths"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &idx) != nil {
		next.ServeHTTP(w, r)
		return
	}
	done := map[string]bool{}
	for _, b := range t.backends {
		rel := strings.TrimPrefix(b.spec.gvPath(), "/")
		if done[rel] {
			continue
		}
		done[rel] = true
		e, ok := idx.Paths[rel]
		if !ok {
			continue
		}
		if merged, ok := d.mergedOpenAPI(r, next, t, rel); ok {
			sum := sha512.Sum512(merged)
			e.ServerRelativeURL = fmt.Sprintf("/openapi/v3/%s?hash=%X", rel, sum)
			idx.Paths[rel] = e
		}
	}
	out, err := json.Marshal(idx)
	if err != nil {
		next.ServeHTTP(w, r)
		return
	}
	writeMerged(w, r, "application/json", out)
}

func setOf(xs []string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}
