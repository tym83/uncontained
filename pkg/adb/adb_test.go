package adb

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSPAKE2Agrees(t *testing.T) {
	pw := []byte("123456 plus exported key material")
	a := newSPAKE2(Alice, clientName, serverName)
	b := newSPAKE2(Bob, serverName, clientName)
	ma, _ := a.generate(pw, nil)
	mb, _ := b.generate(pw, nil)
	ka, err := a.process(mb)
	if err != nil {
		t.Fatal(err)
	}
	kb, err := b.process(ma)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(ka, kb) {
		t.Fatal("keys differ for the same password")
	}
	c := newSPAKE2(Bob, serverName, clientName)
	mc, _ := c.generate([]byte("654321 plus exported key material"), nil)
	kc, _ := a.process(mc)
	if bytes.Equal(ka, kc) {
		t.Fatal("keys agree for different passwords")
	}
}

func TestPublicKeyFormat(t *testing.T) {
	k, err := LoadOrCreateKey(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pub := k.PublicKey("uncontained@test")
	b64, name, _ := strings.Cut(pub, " ")
	if name != "uncontained@test" || len(b64) != 700 { // base64 of 524 bytes
		t.Fatalf("unexpected key %q...", pub[:40])
	}
}

// TestRealAdbd pairs with and runs a command through a real adbd. It runs
// on an Android device as the shell user, with the pairing code and ports
// from Wireless debugging in UNC_ADB_CODE, UNC_ADB_PAIR and UNC_ADB_CONNECT
// (hack/android-pairing-test.sh does this on the emulator in CI).
func TestRealAdbd(t *testing.T) {
	code, pair, connect := os.Getenv("UNC_ADB_CODE"), os.Getenv("UNC_ADB_PAIR"), os.Getenv("UNC_ADB_CONNECT")
	if connect == "" {
		t.Skip("no adbd given")
	}
	k, err := LoadOrCreateKey(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Emulator images do not check keys (ro.adb.secure=0); phones refuse
	// an unpaired key.
	if c, err := Dial(connect, k); err == nil {
		t.Logf("adbd accepted an unpaired key: it does not require authentication here")
		c.Close()
	} else if !errors.Is(err, ErrNotPaired) {
		t.Fatalf("an unpaired key: got %v, want ErrNotPaired", err)
	} else {
		t.Logf("an unpaired key is refused: %v", err)
	}
	if err := Pair(pair, code, k, "uncontained@test"); err != nil {
		t.Fatal(err)
	}
	t.Logf("paired with %s", pair)
	c, err := Dial(connect, k)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	out, err := c.Exec("id", 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("banner %q, id: %s", c.Banner(), out)
	if !strings.Contains(string(out), "uid=2000(shell)") {
		t.Fatalf("not shell: %s", out)
	}
	// A stream to Chrome's DevTools socket, which adbd opens for us.
	s, err := c.Open("localabstract:chrome_devtools_remote")
	if err != nil {
		t.Logf("Chrome's DevTools socket: %v", err)
		return
	}
	defer s.Close()
	_ = s.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := s.Write([]byte("GET /json/version HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(s)
	t.Logf("Chrome over adbd: %s", bytes.TrimSpace(b[bytes.Index(b, []byte("\r\n\r\n"))+4:]))
}
