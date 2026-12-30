package labcp

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	jsonpatch "gopkg.in/evanphx/json-patch.v4"
	"k8s.io/apimachinery/pkg/labels"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
)

// Admin is the bearer token of the administrator of the lab.
const Admin = "lab-admin"

// Server is the API server.
type Server struct {
	store     *store
	resources []*resource

	mu     sync.Mutex
	tokens map[string]string // token: ServiceAccount
}

// New returns a server with the namespaces that uncontained-apiserver has
// after its first start.
func New() (*Server, error) {
	crds, err := custom()
	if err != nil {
		return nil, err
	}
	s := &Server{store: newStore(), resources: append(builtin(), crds...), tokens: map[string]string{}}
	for _, ns := range []string{"default", "kube-system", api.SystemNamespace} {
		if err := s.Create("namespaces", "", object{fieldMetadata: object{fieldName: ns}}); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Create puts an object into the store without a request.
func (s *Server) Create(plural, namespace string, o object) error {
	i := slices.IndexFunc(s.resources, func(r *resource) bool { return r.plural == plural })
	if i < 0 {
		return fmt.Errorf("no type %s", plural)
	}
	o[fieldKind], o[fieldAPIVersion] = s.resources[i].kind, s.resources[i].apiVersion()
	name, _ := meta(o)[fieldName].(string)
	_, err := s.store.update(key{plural, namespace, name}, func(object) (object, error) { return o, nil })
	return err
}

type failure struct {
	code            int
	reason, message string
}

func (f failure) Error() string { return f.message }

func badRequest(message string) failure {
	return failure{http.StatusBadRequest, "BadRequest", message}
}

// status is the Status object that an API server answers with.
func status(result string, more object) object {
	o := object{fieldKind: "Status", fieldAPIVersion: "v1", fieldStatus: result}
	maps.Copy(o, more)
	return o
}

func answer(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func refuse(w http.ResponseWriter, err error) {
	f := failure{http.StatusInternalServerError, "InternalError", err.Error()}
	var c conflict
	switch {
	case errors.As(err, &f):
	case errors.As(err, &c):
		f = failure{http.StatusConflict, "Conflict", c.message}
	}
	answer(w, f.code, status("Failure", object{"code": f.code, "reason": f.reason, "message": f.message}))
}

// request is one parsed request.
type request struct {
	r                    *resource
	namespace, name, sub string
	sel                  labels.Selector
	strict               bool // refuse unknown fields
}

func (q request) key() key { return key{q.r.plural, q.namespace, q.name} }

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/readyz" {
		_, _ = io.WriteString(w, "ok")
		return
	}
	user, err := s.who(r)
	if err != nil {
		refuse(w, err)
		return
	}
	if doc := s.discovery(strings.Trim(r.URL.Path, "/")); doc != nil {
		answer(w, http.StatusOK, doc)
		return
	}
	q, err := s.parse(r)
	if err == nil {
		err = allowed(user, r.Method, q)
	}
	if err != nil {
		refuse(w, err)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Query().Get("watch") != "" && r.URL.Query().Get("watch") != "false":
		s.watch(w, r, q)
	case r.Method == http.MethodGet:
		s.read(w, r, q)
	default:
		code, o, err := s.write(r, q)
		if err != nil {
			refuse(w, err)
			return
		}
		answer(w, code, o)
	}
}

// who returns the ServiceAccount of the request, or "" for the administrator.
func (s *Server) who(r *http.Request) (string, error) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if token == Admin {
		return "", nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if sa := s.tokens[token]; sa != "" {
		return sa, nil
	}
	return "", failure{http.StatusUnauthorized, "Unauthorized", "Unauthorized"}
}

// allowed holds the rules of pkg/enroll and internal/controller for the
// identity of a machine.
func allowed(user, method string, q request) error {
	machine := strings.TrimPrefix(user, "machine-")
	read, write := method == http.MethodGet, method == http.MethodPatch || method == http.MethodPut
	switch {
	case user == "":
		return nil
	case read && (q.r.plural == "runs" || q.r.plural == "machines" || (q.r.plural == "configmaps" && q.name != "")):
		return nil
	case write && q.r.plural == "runs" && q.sub == fieldStatus:
		return nil
	case (read || write) && q.name == machine && (q.r.plural == "machines" || (q.r.plural == "leases" && q.namespace == api.SystemNamespace)):
		return nil
	}
	return failure{http.StatusForbidden, "Forbidden", fmt.Sprintf("%s %q is forbidden: User \"system:serviceaccount:%s:%s\" cannot %s resource %q in API group %q",
		q.r.qualified(), q.name, api.SystemNamespace, user, strings.ToLower(method), q.r.plural, q.r.group)}
}

func (s *Server) parse(r *http.Request) (request, error) {
	missing := failure{http.StatusNotFound, "NotFound", "the server could not find the requested resource"}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	group, at := "", 2
	switch parts[0] {
	case "api":
	case "apis":
		at = 3
	default:
		return request{}, missing
	}
	if len(parts) <= at {
		return request{}, missing
	}
	if at == 3 {
		group = parts[1]
	}
	version, parts := parts[at-1], parts[at:]
	q := request{sel: labels.Everything()}
	if parts[0] == "namespaces" && len(parts) > 2 {
		q.namespace, parts = parts[1], parts[2:]
	}
	for _, x := range s.resources {
		if x.group == group && x.version == version && x.plural == parts[0] {
			q.r = x
		}
	}
	if q.r == nil {
		return q, missing
	}
	if len(parts) > 1 {
		q.name = parts[1]
	}
	if len(parts) > 2 {
		q.sub = parts[2]
	}
	if sel := r.URL.Query().Get("labelSelector"); sel != "" {
		var err error
		if q.sel, err = labels.Parse(sel); err != nil {
			return q, badRequest(err.Error())
		}
	}
	return q, nil
}

func (s *Server) discovery(path string) any {
	groups := []object{}
	lists := map[string][]object{}
	for _, r := range s.resources {
		v := r.apiVersion()
		if _, ok := lists[v]; !ok && r.group != "" {
			version := object{"groupVersion": v, "version": r.version}
			groups = append(groups, object{fieldName: r.group, "versions": []object{version}, "preferredVersion": version})
		}
		verbs := []string{"create", "delete", "get", "list", "patch", "update", "watch"}
		lists[v] = append(lists[v], object{fieldName: r.plural, "singularName": strings.ToLower(r.kind), "namespaced": !r.cluster, fieldKind: r.kind, "shortNames": r.short, "verbs": verbs})
	}
	switch path {
	case "api":
		return object{fieldKind: "APIVersions", "versions": []string{"v1"}}
	case "apis":
		return object{fieldKind: "APIGroupList", fieldAPIVersion: "v1", "groups": groups}
	}
	for v, l := range lists {
		if path == "apis/"+v || path == "api/"+v {
			return object{fieldKind: "APIResourceList", fieldAPIVersion: "v1", "groupVersion": v, "resources": l}
		}
	}
	return nil
}

func notFound(q request) error {
	return failure{http.StatusNotFound, "NotFound", fmt.Sprintf("%s %q not found", q.r.qualified(), q.name)}
}

func (s *Server) read(w http.ResponseWriter, r *http.Request, q request) {
	asTable := strings.Contains(r.Header.Get("Accept"), "as=Table")
	if q.name != "" {
		o := s.store.get(q.key())
		switch {
		case o == nil:
			refuse(w, notFound(q))
		case asTable:
			answer(w, http.StatusOK, q.r.table([]object{o}, ""))
		default:
			answer(w, http.StatusOK, o)
		}
		return
	}
	items, rv := s.store.list(q.r.plural, q.namespace, q.sel)
	version := strconv.FormatInt(rv, 10)
	if asTable {
		answer(w, http.StatusOK, q.r.table(items, version))
		return
	}
	answer(w, http.StatusOK, object{fieldKind: q.r.kind + "List", fieldAPIVersion: q.r.apiVersion(), fieldMetadata: object{fieldVersion: version}, "items": items})
}

const maxBody = 4 << 20

func (s *Server) write(r *http.Request, q request) (int, object, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
	if err != nil {
		return 0, nil, fmt.Errorf("read the body: %w", err)
	}
	if r.Method == http.MethodDelete {
		if s.store.remove(q.key()) == nil {
			return 0, nil, notFound(q)
		}
		return http.StatusOK, status("Success", nil), nil
	}
	if q.sub == "token" {
		return s.token(q)
	}
	q.strict = r.URL.Query().Get("fieldValidation") == "Strict"
	switch r.Method {
	case http.MethodPost:
		o := decode(body)
		if o == nil {
			return 0, nil, badRequest("the body is not a JSON object")
		}
		delete(o, "status")
		q.name, _ = meta(o)[fieldName].(string)
		o, err := s.store.update(q.key(), func(old object) (object, error) {
			if old != nil {
				return nil, failure{http.StatusConflict, "AlreadyExists", fmt.Sprintf("%s %q already exists", q.r.qualified(), q.name)}
			}
			return o, validate(q, o)
		})
		return http.StatusCreated, o, err
	case http.MethodPut, http.MethodPatch:
		o, err := s.store.update(q.key(), func(old object) (object, error) { return change(r.Method, q, old, body) })
		return http.StatusOK, o, err
	}
	return 0, nil, failure{http.StatusMethodNotAllowed, "MethodNotAllowed", "the server does not allow this method on the requested resource"}
}

// change applies a PUT or a merge patch. A request to /status changes only
// the status, and any other request does not change it.
func change(method string, q request, old object, body []byte) (object, error) {
	if old == nil {
		return nil, notFound(q)
	}
	before, err := json.Marshal(old)
	if err != nil {
		return nil, fmt.Errorf("encode the object: %w", err)
	}
	if method == http.MethodPatch {
		if body, err = jsonpatch.MergePatch(before, body); err != nil {
			return nil, badRequest(err.Error())
		}
	}
	o := decode(body)
	if o == nil {
		return nil, badRequest("the body is not a JSON object")
	}
	if v := meta(o)[fieldVersion]; v != nil && v != meta(old)[fieldVersion] {
		return nil, conflict{fmt.Sprintf("Operation cannot be fulfilled on %s %q: the object has been modified; please apply your changes to the latest version and try again", q.r.qualified(), q.name)}
	}
	if q.r.status {
		from, to := old, o
		if q.sub == "status" {
			from, to = o, old
		}
		delete(to, "status")
		if from[fieldStatus] != nil {
			to[fieldStatus] = from[fieldStatus]
		}
		o = to
	}
	return o, validate(q, o)
}

func validate(q request, o object) error {
	if q.name == "" {
		return failure{http.StatusUnprocessableEntity, "Invalid", "metadata.name: Required value: name or generateName is required"}
	}
	var p problems
	q.r.schema.check("", o, &p)
	if q.strict && len(p.unknown) > 0 {
		return badRequest(fmt.Sprintf("%s in version %q cannot be handled as a %s: strict decoding error: %s",
			q.r.kind, q.r.version, q.r.kind, strings.Join(p.unknown, ", ")))
	}
	if len(p.invalid) > 0 {
		list := p.invalid[0]
		if len(p.invalid) > 1 {
			list = "[" + strings.Join(p.invalid, ", ") + "]"
		}
		return failure{http.StatusUnprocessableEntity, "Invalid", fmt.Sprintf("%s.%s %q is invalid: %s", q.r.kind, q.r.group, q.name, list)}
	}
	return nil
}

func (s *Server) token(q request) (int, object, error) {
	if s.store.get(q.key()) == nil {
		return 0, nil, notFound(q)
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	token := hex.EncodeToString(b)
	s.mu.Lock()
	s.tokens[token] = q.name
	s.mu.Unlock()
	return http.StatusCreated, object{fieldKind: "TokenRequest", fieldAPIVersion: "authentication.k8s.io/v1", fieldStatus: object{"token": token}}, nil
}

// --- watch ---

func (s *Server) watch(w http.ResponseWriter, r *http.Request, q request) {
	query := r.URL.Query()
	wake, stop := s.store.subscribe()
	defer stop()
	send := func(kind string, o any) {
		_ = json.NewEncoder(w).Encode(object{"type": kind, "object": o})
	}
	rv, _ := strconv.ParseInt(query.Get("resourceVersion"), 10, 64)
	w.Header().Set("Content-Type", "application/json")
	if query.Get("sendInitialEvents") == "true" {
		items, now := s.store.list(q.r.plural, q.namespace, q.sel)
		for _, o := range items {
			send(added, o)
		}
		rv = now
		send("BOOKMARK", q.r.bookmark(rv, object{"k8s.io/initial-events-end": "true"}))
	}
	flush(w)
	seconds, _ := strconv.Atoi(query.Get("timeoutSeconds"))
	if seconds <= 0 {
		seconds = 300
	}
	timeout := time.NewTimer(time.Duration(seconds) * time.Second)
	defer timeout.Stop()
	for {
		events, ok := s.store.since(rv)
		if !ok {
			send("ERROR", status("Failure", object{"code": http.StatusGone, "reason": "Expired", "message": "too old resource version"}))
			return
		}
		for _, e := range events {
			rv = e.rv
			if kind := q.seen(e); kind != "" {
				send(kind, json.RawMessage(e.object))
			}
		}
		flush(w)
		select {
		case <-wake:
		case <-timeout.C:
			send("BOOKMARK", q.r.bookmark(rv, nil))
			return
		case <-r.Context().Done():
			return
		}
	}
}

// seen is what a watch is told about an event, or "": an object that no longer
// matches its selector is deleted for it.
func (q request) seen(e event) string {
	if e.key.plural != q.r.plural || (q.namespace != "" && e.key.namespace != q.namespace) || (q.name != "" && e.key.name != q.name) {
		return ""
	}
	is, was := q.sel.Matches(e.labels), e.kind != added && q.sel.Matches(e.before)
	switch {
	case e.kind == deleted && was, !is && was:
		return deleted
	case is && !was && e.kind != deleted:
		return added
	case is && was:
		return e.kind
	}
	return ""
}

func (r *resource) bookmark(rv int64, annotations object) object {
	return object{fieldKind: r.kind, fieldAPIVersion: r.apiVersion(), fieldMetadata: object{fieldVersion: strconv.FormatInt(rv, 10), "annotations": annotations}}
}

func flush(w http.ResponseWriter) {
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}
