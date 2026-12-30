package main

import (
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, name, text string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

// newGateway is a gateway in front of a control plane, which is missing the
// kinds of uncontained until started says otherwise.
func newGateway(t *testing.T, started *bool) http.Handler {
	t.Helper()
	backend := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusForbidden)
		} else if !*started && strings.HasPrefix(r.URL.Path, "/apis/uncontained.dev") {
			w.WriteHeader(http.StatusNotFound)
		}
		_, _ = io.WriteString(w, "backend "+r.URL.Path) //nolint:gosec // a test backend whose answer only this test reads, no browser
	}))
	t.Cleanup(backend.Close)
	dir := t.TempDir()
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: backend.Certificate().Raw}))
	write(t, filepath.Join(dir, "site/console/index.html"), "the console")
	write(t, filepath.Join(dir, "site/shared/a.wasm"), "plain")
	write(t, filepath.Join(dir, "site/shared/a.wasm.gz"), "packed")
	g := &gateway{
		backend: backend.URL, caFile: write(t, filepath.Join(dir, "ca.crt"), ca), site: filepath.Join(dir, "site"),
		tokenFile: write(t, filepath.Join(dir, "token"), "secret\n"), server: "https://cp.example.org", trusted: true,
	}
	h, err := g.handler()
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestHandler(t *testing.T) {
	started := false
	h := newGateway(t, &started)
	get := func(path string, header ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		if len(header) == 2 && header[0] != "" {
			r.Header.Set(header[0], header[1])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := get("/console/readyz"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("ready without its kinds: %d", w.Code)
	}
	started = true
	for _, c := range []struct {
		path, header, value string
		code                int
		body                string
	}{
		{"/console/readyz", "", "", 200, ""},
		{"/console/", "", "", 200, "the console"},
		{"/console/missing", "", "", 404, "404 page not found\n"},
		{"/shared/a.wasm", "", "", 200, "plain"},
		{"/shared/a.wasm", "Accept-Encoding", "gzip", 200, "packed"},
		{"/api/v1/secrets", "", "", 403, "backend /api/v1/secrets"}, // the gateway adds no token of its own
		{"/api/v1/secrets", "Authorization", "Bearer secret", 200, "backend /api/v1/secrets"},
		{"/", "Accept", "application/json", 403, "backend /"},
	} {
		w := get(c.path, c.header, c.value)
		if w.Code != c.code || w.Body.String() != c.body {
			t.Errorf("GET %s with %s %q: %d %q", c.path, c.header, c.value, w.Code, w.Body)
		}
	}
	if w := get("/", "Accept", "text/html"); w.Header().Get("Location") != "/console/" {
		t.Errorf("a browser is sent to %q", w.Header().Get("Location"))
	}
	if w := get("/console/config.json"); strings.Contains(w.Body.String(), "CERTIFICATE") || strings.Contains(w.Body.String(), "secret") {
		t.Errorf("the public configuration has too much in it: %s", w.Body)
	}
	if w := get("/console/%2e%2e/%2e%2e/token"); strings.Contains(w.Body.String(), "secret") {
		t.Errorf("a file outside the site is served: %d", w.Code)
	}
}
