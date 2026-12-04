// Package adb pairs with adbd over Android's Wireless debugging and runs
// commands through it as the shell user, without the adb host tools: the
// SPAKE2 pairing protocol, the adb wire protocol over TLS, and adb's RSA
// key format. It lets an app on the phone start a helper as shell (the
// way Shizuku does) after the user enters a pairing code once.
package adb

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"time"
)

// Key is the RSA key adbd learns at pairing and checks at every
// connection, with a self-signed certificate for TLS.
type Key struct {
	RSA  *rsa.PrivateKey
	Cert tls.Certificate
}

// LoadOrCreateKey keeps the key in dir/adbkey (PEM, mode 0600).
func LoadOrCreateKey(dir string) (*Key, error) {
	path := filepath.Join(dir, "adbkey")
	var k *rsa.PrivateKey
	if b, err := os.ReadFile(path); err == nil {
		blk, _ := pem.Decode(b)
		if blk == nil {
			return nil, errors.New("adb: bad key file " + path)
		}
		pk, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
		if err != nil {
			return nil, err
		}
		var ok bool
		if k, ok = pk.(*rsa.PrivateKey); !ok {
			return nil, errors.New("adb: key is not RSA")
		}
	} else {
		var err error
		if k, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			return nil, err
		}
		der, _ := x509.MarshalPKCS8PrivateKey(k)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
			return nil, err
		}
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "uncontained"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(10, 0, 0),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		return nil, err
	}
	return &Key{RSA: k, Cert: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}}, nil
}

// PublicKey encodes the key as adb does (android_pubkey_encode, base64)
// followed by a space and a name such as "uncontained@pixel".
func (k *Key) PublicKey(name string) string {
	n := k.RSA.PublicKey.N
	const size = 256
	buf := make([]byte, 4+4+size+size+4)
	binary.LittleEndian.PutUint32(buf[0:], size/4)
	r32 := new(big.Int).Lsh(big.NewInt(1), 32)
	n0inv := new(big.Int).ModInverse(new(big.Int).Mod(n, r32), r32)
	n0inv.Sub(r32, n0inv)
	binary.LittleEndian.PutUint32(buf[4:], uint32(n0inv.Uint64()))
	putLE(buf[8:8+size], n)
	rr := new(big.Int).Lsh(big.NewInt(1), size*8)
	rr.Mul(rr, rr).Mod(rr, n)
	putLE(buf[8+size:8+2*size], rr)
	binary.LittleEndian.PutUint32(buf[8+2*size:], uint32(k.RSA.PublicKey.E))
	return base64.StdEncoding.EncodeToString(buf) + " " + name
}

func putLE(dst []byte, v *big.Int) {
	b := v.Bytes()
	for i := 0; i < len(b) && i < len(dst); i++ {
		dst[i] = b[len(b)-1-i]
	}
}
