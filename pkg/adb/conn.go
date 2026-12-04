package adb

import (
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// The adb wire protocol: 24-byte little-endian headers (command, arg0,
// arg1, length, checksum, magic) followed by the payload. Over Wireless
// debugging adbd answers our CNXN with STLS and the rest runs over TLS,
// where adbd checks that our certificate's key was paired.

const (
	cmdCNXN = 0x4e584e43
	cmdOPEN = 0x4e45504f
	cmdOKAY = 0x59414b4f
	cmdCLSE = 0x45534c43
	cmdWRTE = 0x45545257
	cmdAUTH = 0x48545541
	cmdSTLS = 0x534c5453

	version     = 0x01000001 // checksums are skipped from this version on
	stlsVersion = 0x01000000
	maxData     = 256 * 1024
)

type message struct {
	cmd, arg0, arg1 uint32
	data            []byte
}

func writeMsg(w io.Writer, m message) error {
	h := make([]byte, 24)
	binary.LittleEndian.PutUint32(h[0:], m.cmd)
	binary.LittleEndian.PutUint32(h[4:], m.arg0)
	binary.LittleEndian.PutUint32(h[8:], m.arg1)
	binary.LittleEndian.PutUint32(h[12:], uint32(len(m.data)))
	var sum uint32
	for _, b := range m.data {
		sum += uint32(b)
	}
	binary.LittleEndian.PutUint32(h[16:], sum)
	binary.LittleEndian.PutUint32(h[20:], m.cmd^0xffffffff)
	_, err := w.Write(append(h, m.data...))
	return err
}

func readMsg(r io.Reader) (message, error) {
	h := make([]byte, 24)
	if _, err := io.ReadFull(r, h); err != nil {
		return message{}, err
	}
	m := message{
		cmd:  binary.LittleEndian.Uint32(h[0:]),
		arg0: binary.LittleEndian.Uint32(h[4:]),
		arg1: binary.LittleEndian.Uint32(h[8:]),
	}
	if binary.LittleEndian.Uint32(h[20:]) != m.cmd^0xffffffff {
		return m, errors.New("adb: bad message magic")
	}
	n := binary.LittleEndian.Uint32(h[12:])
	if n > 1<<20 {
		return m, fmt.Errorf("adb: message of %d bytes", n)
	}
	m.data = make([]byte, n)
	_, err := io.ReadFull(r, m.data)
	return m, err
}

// Conn is an authenticated connection to adbd.
type Conn struct {
	c      net.Conn
	banner string
	nextID uint32
}

// ErrNotPaired is returned when adbd does not know our key.
var ErrNotPaired = errors.New("adb: this key is not paired with the device")

// Dial connects to adbd's Wireless debugging port at addr.
func Dial(addr string, key *Key) (*Conn, error) {
	raw, err := net.DialTimeout("tcp", addr, 10*time.Second)
	if err != nil {
		return nil, err
	}
	_ = raw.SetDeadline(time.Now().Add(30 * time.Second))
	if err := writeMsg(raw, message{cmd: cmdCNXN, arg0: version, arg1: maxData, data: []byte("host::features=shell_v2,cmd\x00")}); err != nil {
		raw.Close()
		return nil, err
	}
	m, err := readMsg(raw)
	if err != nil {
		raw.Close()
		return nil, err
	}
	if m.cmd != cmdSTLS {
		raw.Close()
		return nil, fmt.Errorf("adb: expected STLS, got %08x (is this the Wireless debugging port?)", m.cmd)
	}
	if err := writeMsg(raw, message{cmd: cmdSTLS, arg0: stlsVersion}); err != nil {
		raw.Close()
		return nil, err
	}
	tc := tls.Client(raw, &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, // adbd's certificate is not pinned; our key is what adbd checks
		Certificates:       []tls.Certificate{key.Cert},
	})
	if err := tc.Handshake(); err != nil {
		raw.Close()
		return nil, fmt.Errorf("adb: tls: %w", err)
	}
	for {
		m, err := readMsg(tc)
		if err != nil {
			tc.Close()
			// adbd drops the connection after the handshake when it does not
			// know the client certificate's key.
			return nil, fmt.Errorf("%w (%v)", ErrNotPaired, err)
		}
		if m.cmd == cmdCNXN {
			_ = raw.SetDeadline(time.Time{})
			return &Conn{c: tc, banner: string(bytes.TrimRight(m.data, "\x00")), nextID: 1}, nil
		}
		if m.cmd == cmdAUTH {
			continue // ignored in TLS mode
		}
	}
}

// Banner is adbd's connection banner (device::ro.product.name=...;features=...).
func (c *Conn) Banner() string { return c.banner }

func (c *Conn) Close() error { return c.c.Close() }

// Exec runs a command through the exec: service (no pty, raw output) and
// returns its output once adbd closes the stream.
func (c *Conn) Exec(cmd string, timeout time.Duration) ([]byte, error) {
	local := c.nextID
	c.nextID++
	_ = c.c.SetDeadline(time.Now().Add(timeout))
	defer c.c.SetDeadline(time.Time{})
	if err := writeMsg(c.c, message{cmd: cmdOPEN, arg0: local, data: []byte("exec:" + cmd + "\x00")}); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	var remote uint32
	for {
		m, err := readMsg(c.c)
		if err != nil {
			return out.Bytes(), err
		}
		if m.arg1 != local {
			continue
		}
		switch m.cmd {
		case cmdOKAY:
			remote = m.arg0
		case cmdWRTE:
			remote = m.arg0
			out.Write(m.data)
			if err := writeMsg(c.c, message{cmd: cmdOKAY, arg0: local, arg1: remote}); err != nil {
				return out.Bytes(), err
			}
		case cmdCLSE:
			if remote != 0 {
				_ = writeMsg(c.c, message{cmd: cmdCLSE, arg0: local, arg1: remote})
			}
			return out.Bytes(), nil
		}
	}
}

// Open opens one stream to an adbd service, for example
// "localabstract:chrome_devtools_remote", and hands the connection over to
// it: adbd connects to the socket itself, which the shell user may not.
// Closing the stream closes the connection.
func (c *Conn) Open(service string) (net.Conn, error) {
	local := c.nextID
	c.nextID++
	_ = c.c.SetDeadline(time.Now().Add(10 * time.Second))
	if err := writeMsg(c.c, message{cmd: cmdOPEN, arg0: local, data: []byte(service + "\x00")}); err != nil {
		return nil, err
	}
	for {
		m, err := readMsg(c.c)
		if err != nil {
			return nil, err
		}
		if m.arg1 != local {
			continue
		}
		switch m.cmd {
		case cmdOKAY:
			_ = c.c.SetDeadline(time.Time{})
			s := &stream{c: c, local: local, remote: m.arg0, acks: make(chan struct{}, 1)}
			go s.readLoop()
			return s, nil
		case cmdCLSE:
			return nil, fmt.Errorf("adb: %s refused", service)
		}
	}
}

// stream is one adb stream presented as a net.Conn.
type stream struct {
	c             *Conn
	local, remote uint32
	wmu           sync.Mutex
	acks          chan struct{}

	rmu     sync.Mutex
	pending []byte
	data    chan []byte
	closed  chan struct{}
	once    sync.Once
	init    sync.Once
}

func (s *stream) setup() {
	s.init.Do(func() {
		s.data = make(chan []byte, 16)
		s.closed = make(chan struct{})
	})
}

func (s *stream) readLoop() {
	s.setup()
	defer s.once.Do(func() { close(s.closed) })
	for {
		m, err := readMsg(s.c.c)
		if err != nil || m.arg1 != s.local {
			if err != nil {
				return
			}
			continue
		}
		switch m.cmd {
		case cmdWRTE:
			s.data <- m.data
			s.wmu.Lock()
			err := writeMsg(s.c.c, message{cmd: cmdOKAY, arg0: s.local, arg1: s.remote})
			s.wmu.Unlock()
			if err != nil {
				return
			}
		case cmdOKAY:
			select {
			case s.acks <- struct{}{}:
			default:
			}
		case cmdCLSE:
			return
		}
	}
}

func (s *stream) Read(p []byte) (int, error) {
	s.setup()
	s.rmu.Lock()
	defer s.rmu.Unlock()
	if len(s.pending) == 0 {
		select {
		case b := <-s.data:
			s.pending = b
		case <-s.closed:
			select {
			case b := <-s.data:
				s.pending = b
			default:
				return 0, io.EOF
			}
		}
	}
	n := copy(p, s.pending)
	s.pending = s.pending[n:]
	return n, nil
}

// Write sends at most maxData bytes per message and waits for adbd's OKAY
// before the next one, as the protocol requires.
func (s *stream) Write(p []byte) (int, error) {
	s.setup()
	written := 0
	for len(p) > 0 {
		n := min(len(p), 64*1024)
		s.wmu.Lock()
		err := writeMsg(s.c.c, message{cmd: cmdWRTE, arg0: s.local, arg1: s.remote, data: p[:n]})
		s.wmu.Unlock()
		if err != nil {
			return written, err
		}
		select {
		case <-s.acks:
		case <-s.closed:
			return written, io.ErrClosedPipe
		case <-time.After(30 * time.Second):
			return written, errors.New("adb: no acknowledgement from adbd")
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

func (s *stream) Close() error {
	s.wmu.Lock()
	_ = writeMsg(s.c.c, message{cmd: cmdCLSE, arg0: s.local, arg1: s.remote})
	s.wmu.Unlock()
	return s.c.Close()
}

func (s *stream) LocalAddr() net.Addr                { return s.c.c.LocalAddr() }
func (s *stream) RemoteAddr() net.Addr               { return s.c.c.RemoteAddr() }
func (s *stream) SetDeadline(t time.Time) error      { return s.c.c.SetDeadline(t) }
func (s *stream) SetReadDeadline(t time.Time) error  { return s.c.c.SetReadDeadline(t) }
func (s *stream) SetWriteDeadline(t time.Time) error { return s.c.c.SetWriteDeadline(t) }
