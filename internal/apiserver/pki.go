// Package apiserver wraps the generic control plane sample of KEP-4080 into
// a single binary: certificates, tokens and embedded etcd on first start.
package apiserver

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"
)

// Files are the paths of what Ensure creates in the data directory.
type Files struct {
	Dir, CACert, CAKey, ServingCert, ServingKey, SAKey, SAPub, Tokens, AdminKubeconfig string
}

func FilesIn(dir string) Files {
	p := func(n string) string { return filepath.Join(dir, n) }
	return Files{Dir: dir, CACert: p("ca.crt"), CAKey: p("ca.key"), ServingCert: p("serving.crt"), ServingKey: p("serving.key"),
		SAKey: p("sa.key"), SAPub: p("sa.pub"), Tokens: p("tokens.csv"), AdminKubeconfig: p("admin.kubeconfig")}
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// Ensure creates whatever is missing in dir: a CA, a serving certificate
// for the given names, a service account key pair, an admin token and an
// admin kubeconfig for https://127.0.0.1:port.
func Ensure(dir string, sans []string, port int) (Files, error) {
	f := FilesIn(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return f, err
	}
	if !exists(f.CACert) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return f, err
		}
		tmpl := &x509.Certificate{
			SerialNumber: serial(), Subject: pkix.Name{CommonName: "uncontained-ca"},
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(10, 0, 0),
			KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature | x509.KeyUsageCRLSign,
			BasicConstraintsValid: true, IsCA: true,
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
		if err != nil {
			return f, err
		}
		if err := writePEM(f.CACert, "CERTIFICATE", der, 0o644); err != nil {
			return f, err
		}
		kb, _ := x509.MarshalECPrivateKey(key)
		if err := writePEM(f.CAKey, "EC PRIVATE KEY", kb, 0o600); err != nil {
			return f, err
		}
		_ = os.Remove(f.ServingCert)
	}
	if !exists(f.ServingCert) {
		if err := serving(f, sans); err != nil {
			return f, err
		}
	}
	if !exists(f.SAKey) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return f, err
		}
		kb, _ := x509.MarshalECPrivateKey(key)
		if err := writePEM(f.SAKey, "EC PRIVATE KEY", kb, 0o600); err != nil {
			return f, err
		}
		pb, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
		if err := writePEM(f.SAPub, "PUBLIC KEY", pb, 0o644); err != nil {
			return f, err
		}
	}
	if !exists(f.Tokens) {
		b := make([]byte, 24)
		_, _ = rand.Read(b)
		tok := hex.EncodeToString(b)
		if err := os.WriteFile(f.Tokens, []byte(fmt.Sprintf("%s,admin,admin,\"system:masters\"\n", tok)), 0o600); err != nil {
			return f, err
		}
		ca, _ := os.ReadFile(f.CACert)
		kc := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: uncontained
  cluster:
    server: https://127.0.0.1:%d
    certificate-authority-data: %s
users:
- name: admin
  user:
    token: %s
contexts:
- name: uncontained
  context: {cluster: uncontained, user: admin, namespace: default}
current-context: uncontained
`, port, b64(ca), tok)
		if err := os.WriteFile(f.AdminKubeconfig, []byte(kc), 0o600); err != nil {
			return f, err
		}
	}
	return f, nil
}

func serving(f Files, sans []string) error {
	caPEM, err := os.ReadFile(f.CACert)
	if err != nil {
		return err
	}
	keyPEM, err := os.ReadFile(f.CAKey)
	if err != nil {
		return err
	}
	cb, _ := pem.Decode(caPEM)
	kb, _ := pem.Decode(keyPEM)
	if cb == nil || kb == nil {
		return fmt.Errorf("bad CA files in %s", f.Dir)
	}
	ca, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return err
	}
	caKey, err := x509.ParseECPrivateKey(kb.Bytes)
	if err != nil {
		return err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial(), Subject: pkix.Name{CommonName: "uncontained-apiserver"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(5, 0, 0),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	host, _ := os.Hostname()
	for _, n := range append([]string{"localhost", "127.0.0.1", "::1", host}, sans...) {
		if n == "" {
			continue
		}
		if ip := net.ParseIP(n); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, n)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		return err
	}
	if err := writePEM(f.ServingCert, "CERTIFICATE", der, 0o644); err != nil {
		return err
	}
	b, _ := x509.MarshalECPrivateKey(key)
	return writePEM(f.ServingKey, "EC PRIVATE KEY", b, 0o600)
}

func serial() *big.Int {
	n, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	return n
}

func writePEM(path, typ string, der []byte, mode os.FileMode) error {
	return os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), mode)
}
