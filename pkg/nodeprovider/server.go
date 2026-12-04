package nodeprovider

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
)

// ServerOptions configure the kubelet API endpoint.
type ServerOptions struct {
	// CertFile and KeyFile serve TLS; when empty a self-signed
	// certificate for NodeIP is made at start (the stand's kube-apiserver
	// does not verify kubelet certificates).
	CertFile, KeyFile string
	// ClientCAFile, when set, makes client certificates signed by it
	// mandatory (the module's kube-apiserver has one from the core's CA).
	ClientCAFile string
	// StreamClients are the common names of client certificates allowed
	// to exec, attach and forward ports; these need ClientCAFile.
	StreamClients []string
	// DNSNames go into the self-signed certificate.
	DNSNames []string
}

// servingCert loads the serving certificate or makes a self-signed one,
// once for both endpoints.
func (p *Provider) servingCert(so ServerOptions) (tls.Certificate, error) {
	p.certOnce.Do(func() {
		if so.CertFile != "" {
			p.cert, p.certErr = tls.LoadX509KeyPair(so.CertFile, so.KeyFile)
			return
		}
		p.cert, p.certErr = selfSigned(p.o.NodeIP, so.DNSNames)
	})
	return p.cert, p.certErr
}

// Serve runs the kubelet API: container logs from the Runs' output,
// /healthz, and exec, attach and port forwarding through the machines'
// tunnels.
func (p *Provider) Serve(ctx context.Context, so ServerOptions) error {
	cert, err := p.servingCert(so)
	if err != nil {
		return err
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}
	if so.ClientCAFile != "" {
		b, err := os.ReadFile(so.ClientCAFile)
		if err != nil {
			return err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(b) {
			return fmt.Errorf("no certificates in %s", so.ClientCAFile)
		}
		cfg.ClientCAs, cfg.ClientAuth = pool, tls.RequireAndVerifyClientCert
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("GET /containerLogs/{ns}/{pod}/{container}", p.containerLogs)
	streams := p.streamAuth(so)
	for _, pat := range []string{"/exec/{ns}/{pod}/{container}", "/exec/{ns}/{pod}/{uid}/{container}"} {
		mux.HandleFunc(pat, streams(p.serveExec))
	}
	for _, pat := range []string{"/attach/{ns}/{pod}/{container}", "/attach/{ns}/{pod}/{uid}/{container}"} {
		mux.HandleFunc(pat, streams(p.serveAttach))
	}
	for _, pat := range []string{"/portForward/{ns}/{pod}", "/portForward/{ns}/{pod}/{uid}"} {
		mux.HandleFunc(pat, streams(p.servePortForward))
	}
	mux.HandleFunc("/run/", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unc-node-provider: /run is not implemented, use /exec", http.StatusNotImplemented)
	})
	srv := &http.Server{
		Addr:      net.JoinHostPort("", strconv.Itoa(p.o.Port)),
		Handler:   mux,
		TLSConfig: cfg,
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	p.o.Logf("kubelet API on :%d", p.o.Port)
	err = srv.ListenAndServeTLS("", "")
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

func selfSigned(ip string, dnsNames []string) (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "unc-node-provider"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(365 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if a := net.ParseIP(ip); a != nil {
		tmpl.IPAddresses = []net.IP{a}
	}
	tmpl.DNSNames = dnsNames
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}

func (p *Provider) getRun(ctx context.Context, ns, name string) (*api.Run, error) {
	u, err := p.dyn.Resource(runsGVR).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	r := &api.Run{}
	return r, fromUnstructured(u, r)
}

// NewLines returns what cur holds after the part it shares with prev: the
// output ring keeps the last lines, so the end of prev is the start of
// cur's overlap.
func NewLines(prev, cur []string) []string {
	for k := min(len(prev), len(cur)); k > 0; k-- {
		match := true
		for i := 0; i < k; i++ {
			if prev[len(prev)-k+i] != cur[i] {
				match = false
				break
			}
		}
		if match {
			return cur[k:]
		}
	}
	return cur
}

// containerLogs serves `kubectl logs` from the Run's output: the agent
// keeps the last lines of a Run in its status. follow polls the Run.
func (p *Provider) containerLogs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ns, podName, container := r.PathValue("ns"), r.PathValue("pod"), r.PathValue("container")
	q := r.URL.Query()
	run, err := p.getRun(ctx, ns, RunName(podName, container))
	if err != nil {
		http.Error(w, fmt.Sprintf("container %s of pod %s/%s: %v", container, ns, podName, err), http.StatusNotFound)
		return
	}
	lines := run.Status.Output
	if t, err := strconv.Atoi(q.Get("tailLines")); err == nil && t >= 0 && t < len(lines) {
		lines = lines[len(lines)-t:]
	}
	limit := -1
	if l, err := strconv.Atoi(q.Get("limitBytes")); err == nil && l > 0 {
		limit = l
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	written := 0
	write := func(ls []string) bool {
		for _, l := range ls {
			s := l + "\n"
			if limit >= 0 && written+len(s) > limit {
				_, _ = w.Write([]byte(s[:limit-written]))
				return false
			}
			n, err := w.Write([]byte(s))
			written += n
			if err != nil {
				return false
			}
		}
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		return true
	}
	if !write(lines) {
		return
	}
	if q.Get("follow") != "true" {
		return
	}
	prev := run.Status.Output
	uid := run.UID
	for {
		if run.Status.Phase == api.PhaseSucceeded || run.Status.Phase == api.PhaseFailed {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
		run, err = p.getRun(ctx, ns, RunName(podName, container))
		if err != nil || run.UID != uid {
			return
		}
		if !write(NewLines(prev, run.Status.Output)) {
			return
		}
		prev = run.Status.Output
	}
}
