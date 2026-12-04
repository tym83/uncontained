package adb

import (
	"crypto/rand"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash"
	"math/big"

	"filippo.io/edwards25519"
)

// SPAKE2 over edwards25519, compatible with BoringSSL's spake25519.cc,
// which adbd uses for pairing. Scalars are handled as plain integers
// (double-and-add) because BoringSSL multiplies by scalars of up to 8·l:
// the private key is a multiple of eight to clear the cofactor, and the
// password scalar has multiples of l added so that it is too.

var (
	order, _ = new(big.Int).SetString("7237005577332262213973186563042994240857116359379907606001950938285454250989", 10)
	pointM   = mustPoint("5ada7e4bf6ddd9adb6626d32131c6b5c51a1e347a3478f53cfcf441b88eed12e")
	pointN   = mustPoint("10e3df0ae37d8e7a99b5fe74b44672103dbddcbd06af680d71329a11693bc778")
)

func mustPoint(h string) *edwards25519.Point {
	b, _ := hex.DecodeString(h)
	p, err := new(edwards25519.Point).SetBytes(b)
	if err != nil {
		panic(err)
	}
	return p
}

// leInt reads a little-endian integer.
func leInt(b []byte) *big.Int {
	r := make([]byte, len(b))
	for i := range b {
		r[len(b)-1-i] = b[i]
	}
	return new(big.Int).SetBytes(r)
}

// mul computes n·P for any non-negative n.
func mul(p *edwards25519.Point, n *big.Int) *edwards25519.Point {
	acc := edwards25519.NewIdentityPoint()
	for i := n.BitLen() - 1; i >= 0; i-- {
		acc.Add(acc, acc)
		if n.Bit(i) == 1 {
			acc.Add(acc, p)
		}
	}
	return acc
}

type Role int

const (
	Alice Role = iota // the adb client
	Bob               // adbd
)

type spake2 struct {
	role              Role
	myName, theirName []byte
	private           *big.Int
	passwordScalar    *big.Int
	passwordHash      []byte
	myMsg             []byte
}

func newSPAKE2(role Role, myName, theirName []byte) *spake2 {
	return &spake2{role: role, myName: myName, theirName: theirName}
}

// generate returns this side's message for the password; random is the
// 64-byte private seed (nil for crypto/rand).
func (s *spake2) generate(password, random []byte) ([]byte, error) {
	if random == nil {
		random = make([]byte, 64)
		if _, err := rand.Read(random); err != nil {
			return nil, err
		}
	}
	priv := new(big.Int).Mod(leInt(random), order)
	s.private = priv.Lsh(priv, 3)
	P := mul(edwards25519.NewGeneratorPoint(), s.private)

	h := sha512.Sum512(password)
	s.passwordHash = h[:]
	ps := new(big.Int).Mod(leInt(h[:]), order)
	o := new(big.Int).Set(order)
	for _, bit := range []uint{0, 1, 2} {
		if ps.Bit(int(bit)) == 1 {
			ps.Add(ps, o)
		}
		o = new(big.Int).Lsh(o, 1)
	}
	s.passwordScalar = ps
	mine := pointM
	if s.role == Bob {
		mine = pointN
	}
	Pstar := new(edwards25519.Point).Add(P, mul(mine, ps))
	s.myMsg = Pstar.Bytes()
	return s.myMsg, nil
}

func lenPrefixed(h hash.Hash, b []byte) {
	var l [8]byte
	binary.LittleEndian.PutUint64(l[:], uint64(len(b)))
	h.Write(l[:])
	h.Write(b)
}

// process derives the 64-byte shared key from the peer's message.
func (s *spake2) process(theirMsg []byte) ([]byte, error) {
	if len(theirMsg) != 32 || s.myMsg == nil {
		return nil, errors.New("spake2: bad message")
	}
	Qstar, err := new(edwards25519.Point).SetBytes(theirMsg)
	if err != nil {
		return nil, errors.New("spake2: peer point is not on the curve")
	}
	theirs := pointN
	if s.role == Bob {
		theirs = pointM
	}
	Q := new(edwards25519.Point).Subtract(Qstar, mul(theirs, s.passwordScalar))
	dh := mul(Q, s.private).Bytes()
	h := sha512.New()
	if s.role == Alice {
		lenPrefixed(h, s.myName)
		lenPrefixed(h, s.theirName)
		lenPrefixed(h, s.myMsg)
		lenPrefixed(h, theirMsg)
	} else {
		lenPrefixed(h, s.theirName)
		lenPrefixed(h, s.myName)
		lenPrefixed(h, theirMsg)
		lenPrefixed(h, s.myMsg)
	}
	lenPrefixed(h, dh)
	lenPrefixed(h, s.passwordHash)
	return h.Sum(nil), nil
}
