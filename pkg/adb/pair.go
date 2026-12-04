package adb

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

// Pairing protocol of adbd (pairing_connection.cpp): TLS 1.3, SPAKE2 keyed
// with the code plus keying material exported from TLS, then each side
// sends its PeerInfo encrypted with AES-128-GCM.

const (
	pairVersion    = 1
	pairSPAKE2     = 0
	pairPeerInfo   = 1
	peerInfoSize   = 8192
	peerRSAPubKey  = 0
	maxPairPayload = 2 * peerInfoSize
)

var (
	clientName = []byte("adb pair client\x00")
	serverName = []byte("adb pair server\x00")
)

type gcm struct {
	aead     cipher.AEAD
	enc, dec uint64
}

func newGCM(keyMaterial []byte) (*gcm, error) {
	key, err := hkdf.Key(sha256.New, keyMaterial, nil, "adb pairing_auth aes-128-gcm key", 16)
	if err != nil {
		return nil, err
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	a, err := cipher.NewGCM(b)
	if err != nil {
		return nil, err
	}
	return &gcm{aead: a}, nil
}

func nonce(seq uint64) []byte {
	n := make([]byte, 12)
	binary.LittleEndian.PutUint64(n, seq)
	return n
}

func (g *gcm) seal(p []byte) []byte {
	out := g.aead.Seal(nil, nonce(g.enc), p, nil)
	g.enc++
	return out
}

func (g *gcm) open(c []byte) ([]byte, error) {
	out, err := g.aead.Open(nil, nonce(g.dec), c, nil)
	g.dec++
	return out, err
}

func writePacket(w io.Writer, typ byte, payload []byte) error {
	h := []byte{pairVersion, typ, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(h[2:], uint32(len(payload)))
	if _, err := w.Write(append(h, payload...)); err != nil {
		return err
	}
	return nil
}

func readPacket(r io.Reader, want byte) ([]byte, error) {
	h := make([]byte, 6)
	if _, err := io.ReadFull(r, h); err != nil {
		return nil, err
	}
	if h[0] != pairVersion || h[1] != want {
		return nil, fmt.Errorf("adb pairing: unexpected packet version %d type %d", h[0], h[1])
	}
	n := binary.BigEndian.Uint32(h[2:])
	if n == 0 || n > maxPairPayload {
		return nil, fmt.Errorf("adb pairing: bad payload size %d", n)
	}
	p := make([]byte, n)
	_, err := io.ReadFull(r, p)
	return p, err
}

// ErrWrongCode means adbd could not decrypt our PeerInfo or we its.
var ErrWrongCode = errors.New("adb pairing: wrong pairing code")

// Pair registers key with adbd at addr (the pairing port shown next to the
// code in Wireless debugging). name ends up in the list of paired devices.
func Pair(addr, code string, key *Key, name string) error {
	raw, err := net.DialTimeout("tcp", addr, 10*time.Second)
	if err != nil {
		return err
	}
	defer raw.Close()
	_ = raw.SetDeadline(time.Now().Add(60 * time.Second))
	conn := tls.Client(raw, &tls.Config{
		MinVersion:         tls.VersionTLS13,
		MaxVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, // authenticated by SPAKE2 below
		Certificates:       []tls.Certificate{key.Cert},
	})
	if err := conn.Handshake(); err != nil {
		return fmt.Errorf("adb pairing: tls: %w", err)
	}
	cs := conn.ConnectionState()
	ekm, err := cs.ExportKeyingMaterial("adb-label\x00", nil, 64)
	if err != nil {
		return err
	}
	password := append([]byte(code), ekm...)
	s := newSPAKE2(Alice, clientName, serverName)
	msg, err := s.generate(password, nil)
	if err != nil {
		return err
	}
	if err := writePacket(conn, pairSPAKE2, msg); err != nil {
		return err
	}
	theirs, err := readPacket(conn, pairSPAKE2)
	if err != nil {
		return fmt.Errorf("adb pairing: %w", err)
	}
	km, err := s.process(theirs)
	if err != nil {
		return err
	}
	g, err := newGCM(km)
	if err != nil {
		return err
	}
	info := make([]byte, peerInfoSize)
	info[0] = peerRSAPubKey
	copy(info[1:peerInfoSize-1], key.PublicKey(name))
	if err := writePacket(conn, pairPeerInfo, g.seal(info)); err != nil {
		return err
	}
	enc, err := readPacket(conn, pairPeerInfo)
	if err != nil {
		// adbd closes the connection when it cannot decrypt our PeerInfo.
		return ErrWrongCode
	}
	if _, err := g.open(enc); err != nil {
		return ErrWrongCode
	}
	return nil
}
