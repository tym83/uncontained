package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/tym83/uncontained/pkg/agent"
)

type gateway struct {
	listen, backend, dir, caFile, tokenFile, site, server, secret string
	trusted                                                       bool
}

func (g *gateway) file(name string) string { return filepath.Join(g.dir, name) }

func (g *gateway) serve(ctx context.Context) error {
	if g.caFile == "" {
		g.caFile = g.file("ca.crt")
	}
	// uncontained-apiserver makes the files when it starts for the first time.
	for !exists(g.caFile) || !exists(g.file("serving.key")) {
		log.Printf("waiting for the certificates in %s", g.dir)
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for the certificates: %w", ctx.Err())
		case <-time.After(time.Second):
		}
	}
	h, err := g.handler()
	if err != nil {
		return err
	}
	s := &http.Server{
		Addr: g.listen, Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute,
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12},
	}
	go func() {
		<-ctx.Done()
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if s.Shutdown(stop) != nil {
			_ = s.Close() // open watches
		}
	}()
	log.Printf("listening on %s for %s", g.listen, g.backend)
	err = s.ListenAndServeTLS(g.file("serving.crt"), g.file("serving.key"))
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return fmt.Errorf("serve: %w", err)
}

func exists(name string) bool {
	_, err := os.Stat(name)
	return err == nil
}

func (g *gateway) handler() (http.Handler, error) {
	backend, err := url.Parse(g.backend)
	if err != nil {
		return nil, fmt.Errorf("backend: %w", err)
	}
	ca, err := os.ReadFile(g.caFile)
	if err != nil {
		return nil, fmt.Errorf("the CA of the backend: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, fmt.Errorf("no certificate in %s", g.caFile)
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(backend)
			r.SetXForwarded()
		},
		// HTTP/1.1, because an agent's tunnel upgrades its connection.
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, MaxIdleConnsPerHost: 64, IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second},
		FlushInterval: -1, // watches
	}
	config := map[string]any{"server": g.server, "tokenHint": g.secret, "version": agent.Version, "ca": string(ca)}
	if g.trusted {
		config["ca"] = ""
	}
	site := files{g.site}
	client := &http.Client{Transport: proxy.Transport, Timeout: 5 * time.Second}
	mux := http.NewServeMux()
	mux.Handle("/", proxy)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Accept"), "text/html") {
			http.Redirect(w, r, "/console/", http.StatusFound)
			return
		}
		proxy.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /console/healthz", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("GET /console/readyz", func(w http.ResponseWriter, r *http.Request) {
		if err := g.ready(r.Context(), client); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
		}
	})
	mux.HandleFunc("GET /console/config.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(config)
	})
	mux.Handle("GET /console/", site)
	mux.Handle("GET /shared/", site)
	return mux, nil
}

// ready says whether machines can join. The control plane is ready before
// that: it creates the kinds and the namespace of the machines after it starts.
func (g *gateway) ready(ctx context.Context, client *http.Client) error {
	if g.tokenFile == "" {
		return errors.New("no --token-file")
	}
	token, err := os.ReadFile(g.tokenFile)
	if err != nil {
		return fmt.Errorf("the token: %w", err)
	}
	for _, p := range []string{
		"/apis/uncontained.dev/v1alpha1/machines?limit=1",
		"/apis/uncontained.dev/v1alpha1/programs?limit=1",
		"/apis/uncontained.dev/v1alpha1/runs?limit=1",
		"/api/v1/namespaces/uncontained-system",
	} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.backend+p, nil)
		if err != nil {
			return fmt.Errorf("backend: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
		resp, err := client.Do(req)
		if err != nil {
			return errors.New("the control plane does not answer")
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s: %s", p, resp.Status)
		}
	}
	return nil
}

// files serves a directory and nothing outside it, and the .gz file next to a
// file to a browser that takes it.
type files struct{ dir string }

func (f files) open(name string) (*os.File, error) {
	return os.OpenInRoot(f.dir, strings.TrimPrefix(name, "/")) //nolint:wrapcheck // the caller answers 404 to any error and shows none
}

func (f files) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "frame-ancestors 'none'")
	h.Set("Cache-Control", "no-cache")
	name := path.Clean(r.URL.Path)
	if strings.HasSuffix(r.URL.Path, "/") {
		name = path.Join(name, "index.html")
	}
	file, err := f.open(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}
	switch path.Ext(name) {
	case ".wasm":
		h.Set("Content-Type", "application/wasm")
	case ".js":
		h.Set("Content-Type", "text/javascript")
	case ".yaml":
		h.Set("Content-Type", "text/plain; charset=utf-8")
	}
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		if packed, err := f.open(name + ".gz"); err == nil {
			defer func() { _ = packed.Close() }()
			h.Set("Content-Encoding", "gzip")
			h.Set("Vary", "Accept-Encoding")
			file = packed
		}
	}
	http.ServeContent(w, r, name, info.ModTime(), file)
}
