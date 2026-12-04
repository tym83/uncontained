package adb

import (
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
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

// Conn is an authenticated connection to adbd that carries any number of
// streams, one reader dispatching adbd's messages to them. Keeping one
// connection open is kinder to adbd than connecting for every request.
type Conn struct {
	c      net.Conn
	banner string

	wmu     sync.Mutex // one message at a time on the wire
	mu      sync.Mutex
	nextID  uint32
	streams map[uint32]*stream
	done    chan struct{}
	err     error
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
			c := &Conn{c: tc, banner: string(bytes.TrimRight(m.data, "\x00")), nextID: 1,
				streams: map[uint32]*stream{}, done: make(chan struct{})}
			go c.readLoop()
			return c, nil
		}
		if m.cmd == cmdAUTH {
			continue // ignored in TLS mode
		}
	}
}

// Banner is adbd's connection banner (device::ro.product.name=...;features=...).
func (c *Conn) Banner() string { return c.banner }

// Close closes the connection and every stream on it.
func (c *Conn) Close() error { return c.c.Close() }

// Done is closed when the connection is gone; Err then says why.
func (c *Conn) Done() <-chan struct{} { return c.done }

func (c *Conn) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *Conn) write(m message) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return writeMsg(c.c, m)
}

func (c *Conn) readLoop() {
	var err error
	defer func() {
		c.mu.Lock()
		c.err = err
		streams := c.streams
		c.streams = map[uint32]*stream{}
		c.mu.Unlock()
		for _, s := range streams {
			s.closeLocal()
		}
		close(c.done)
		c.c.Close()
	}()
	for {
		var m message
		if m, err = readMsg(c.c); err != nil {
			return
		}
		c.mu.Lock()
		s := c.streams[m.arg1]
		c.mu.Unlock()
		if s == nil {
			if m.cmd == cmdWRTE || m.cmd == cmdOKAY {
				// A stream we no longer know: tell adbd it is closed.
				_ = c.write(message{cmd: cmdCLSE, arg0: m.arg1, arg1: m.arg0})
			}
			continue
		}
		switch m.cmd {
		case cmdOKAY:
			s.okay(m.arg0)
		case cmdWRTE:
			s.deliver(m.data)
			if err = c.write(message{cmd: cmdOKAY, arg0: s.local, arg1: m.arg0}); err != nil {
				return
			}
		case cmdCLSE:
			c.forget(s.local)
			s.closeLocal()
		}
	}
}

func (c *Conn) forget(id uint32) {
	c.mu.Lock()
	delete(c.streams, id)
	c.mu.Unlock()
}

// Open opens a stream to an adbd service, for example
// "localabstract:chrome_devtools_remote" (adbd connects to the socket
// itself, which the shell user may not) or "exec:id".
func (c *Conn) Open(service string) (net.Conn, error) {
	c.mu.Lock()
	if c.err != nil || c.streams == nil {
		c.mu.Unlock()
		return nil, errors.New("adb: connection closed")
	}
	local := c.nextID
	c.nextID++
	s := &stream{c: c, local: local, opened: make(chan uint32, 1), acks: make(chan struct{}, 1),
		data: make(chan []byte, 64), closed: make(chan struct{})}
	c.streams[local] = s
	c.mu.Unlock()
	if err := c.write(message{cmd: cmdOPEN, arg0: local, data: []byte(service + "\x00")}); err != nil {
		c.forget(local)
		return nil, err
	}
	select {
	case remote := <-s.opened:
		s.remote = remote
		return s, nil
	case <-s.closed:
		return nil, fmt.Errorf("adb: %s refused", service)
	case <-time.After(10 * time.Second):
		c.forget(local)
		return nil, fmt.Errorf("adb: %s: no answer", service)
	}
}

// Exec runs a command through the exec: service (no pty, raw output) and
// returns its output once adbd closes the stream.
func (c *Conn) Exec(cmd string, timeout time.Duration) ([]byte, error) {
	s, err := c.Open("exec:" + cmd)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	_ = s.SetReadDeadline(time.Now().Add(timeout))
	return io.ReadAll(s)
}

// stream is one adb stream presented as a net.Conn.
type stream struct {
	c             *Conn
	local, remote uint32
	opened        chan uint32
	acks          chan struct{}
	data          chan []byte
	closed        chan struct{}
	once          sync.Once
	isOpen        bool

	rmu     sync.Mutex
	pending []byte

	dmu      sync.Mutex
	deadline time.Time
}

func (s *stream) okay(remote uint32) {
	if !s.isOpen {
		s.isOpen = true
		s.opened <- remote
		return
	}
	select {
	case s.acks <- struct{}{}:
	default:
	}
}

func (s *stream) deliver(b []byte) {
	select {
	case s.data <- b:
	case <-s.closed:
	}
}

func (s *stream) closeLocal() { s.once.Do(func() { close(s.closed) }) }

func (s *stream) Read(p []byte) (int, error) {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	if len(s.pending) == 0 {
		var timeout <-chan time.Time
		s.dmu.Lock()
		dl := s.deadline
		s.dmu.Unlock()
		if !dl.IsZero() {
			t := time.NewTimer(time.Until(dl))
			defer t.Stop()
			timeout = t.C
		}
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
		case <-timeout:
			return 0, os.ErrDeadlineExceeded
		}
	}
	n := copy(p, s.pending)
	s.pending = s.pending[n:]
	return n, nil
}

// Write sends at most 64 KiB per message and waits for adbd's OKAY before
// the next one, as the protocol requires.
func (s *stream) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		n := min(len(p), 64*1024)
		if err := s.c.write(message{cmd: cmdWRTE, arg0: s.local, arg1: s.remote, data: p[:n]}); err != nil {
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

// Close closes the stream; the connection stays open for others.
func (s *stream) Close() error {
	s.c.forget(s.local)
	select {
	case <-s.closed:
	default:
		_ = s.c.write(message{cmd: cmdCLSE, arg0: s.local, arg1: s.remote})
	}
	s.closeLocal()
	return nil
}

func (s *stream) LocalAddr() net.Addr  { return s.c.c.LocalAddr() }
func (s *stream) RemoteAddr() net.Addr { return s.c.c.RemoteAddr() }
func (s *stream) SetDeadline(t time.Time) error {
	return s.SetReadDeadline(t)
}
func (s *stream) SetReadDeadline(t time.Time) error {
	s.dmu.Lock()
	s.deadline = t
	s.dmu.Unlock()
	return nil
}
func (s *stream) SetWriteDeadline(time.Time) error { return nil }
