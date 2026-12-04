// Package tunnel is the reverse channel between an uncontained agent and
// the node provider, which carries `kubectl exec`, `attach` and
// `port-forward` to machines behind NAT.
//
// The agent opens one WebSocket to the core,
//
//	GET /apis/tunnel.uncontained.dev/v1alpha1/machines/<name>/proxy
//
// with the bearer token it already uses. The core authenticates it and
// hands the connection to the node provider through its aggregator (an
// APIService for tunnel.uncontained.dev), with the agent's identity in the
// front-proxy headers; the provider accepts it only from the identity that
// may write that Machine's status. Over the WebSocket runs a yamux
// session in which the provider is the client: every exec, attach or
// forwarded TCP connection is one yamux stream that starts with a Request
// as a JSON line. Exec and attach then exchange frames (Frame*), a
// forwarded connection carries raw bytes after the agent's Ready frame.
//
// The subresource is called proxy, like nodes/proxy, because the API
// server treats requests to proxy subresources as long-running: they get
// no request timeout and hold no priority-and-fairness seat.
package tunnel

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hashicorp/yamux"
)

// The API group, version and path of the tunnel.
const (
	Group   = "tunnel.uncontained.dev"
	Version = "v1alpha1"
)

// Path is the tunnel endpoint of a machine, relative to the API server.
func Path(machine string) string {
	return "/apis/" + Group + "/" + Version + "/machines/" + machine + "/proxy"
}

// Operations of a Request.
const (
	OpExec        = "exec"
	OpAttach      = "attach"
	OpPortForward = "portforward"
)

// Request opens a stream.
type Request struct {
	Op string `json:"op"`
	// Namespace and Run name the Run whose isolation exec enters and
	// whose output attach follows.
	Namespace string   `json:"namespace,omitempty"`
	Run       string   `json:"run,omitempty"`
	Command   []string `json:"command,omitempty"`
	TTY       bool     `json:"tty,omitempty"`
	Stdin     bool     `json:"stdin,omitempty"`
	Width     uint16   `json:"width,omitempty"`
	Height    uint16   `json:"height,omitempty"`
	// Port is the TCP port to forward to (port-forward).
	Port int32 `json:"port,omitempty"`
	// Host is the address to forward to when the Pod has one of its own
	// (an illumos zone); empty means the machine's loopback.
	Host string `json:"host,omitempty"`
}

// Frame types.
const (
	FrameStdin    byte = 0
	FrameStdout   byte = 1
	FrameStderr   byte = 2
	FrameResize   byte = 3 // width, height: two big-endian uint16
	FrameExit     byte = 4 // JSON Exit
	FrameStdinEOF byte = 5
	FrameReady    byte = 6 // port-forward connected; raw bytes follow
)

// Exit ends an exec or attach stream.
type Exit struct {
	Code  int    `json:"code"`
	Error string `json:"error,omitempty"`
}

const maxFrame = 1 << 20

// WriteRequest sends the opening line of a stream.
func WriteRequest(w io.Writer, r Request) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

// ReadRequest reads the opening line byte by byte, so that nothing after
// it is consumed.
func ReadRequest(r io.Reader) (Request, error) {
	var line []byte
	b := make([]byte, 1)
	for len(line) < 64<<10 {
		if _, err := io.ReadFull(r, b); err != nil {
			return Request{}, err
		}
		if b[0] == '\n' {
			var req Request
			return req, json.Unmarshal(line, &req)
		}
		line = append(line, b[0])
	}
	return Request{}, errors.New("request line too long")
}

// FrameWriter writes frames; it is safe for concurrent use.
type FrameWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func NewFrameWriter(w io.Writer) *FrameWriter { return &FrameWriter{w: w} }

func (f *FrameWriter) Frame(typ byte, p []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	var h [5]byte
	h[0] = typ
	binary.BigEndian.PutUint32(h[1:], uint32(len(p)))
	if _, err := f.w.Write(h[:]); err != nil {
		return err
	}
	_, err := f.w.Write(p)
	return err
}

// Exit sends the exit frame.
func (f *FrameWriter) Exit(code int, err error) error {
	e := Exit{Code: code}
	if err != nil {
		e.Error = err.Error()
	}
	b, _ := json.Marshal(e)
	return f.Frame(FrameExit, b)
}

// Resize sends a terminal size.
func (f *FrameWriter) Resize(width, height uint16) error {
	var p [4]byte
	binary.BigEndian.PutUint16(p[:2], width)
	binary.BigEndian.PutUint16(p[2:], height)
	return f.Frame(FrameResize, p[:])
}

// Writer returns an io.Writer that wraps every write in a frame of typ.
func (f *FrameWriter) Writer(typ byte) io.Writer { return frameOut{f, typ} }

type frameOut struct {
	f   *FrameWriter
	typ byte
}

func (o frameOut) Write(p []byte) (int, error) {
	for off := 0; off < len(p); off += maxFrame {
		end := min(off+maxFrame, len(p))
		if err := o.f.Frame(o.typ, p[off:end]); err != nil {
			return off, err
		}
	}
	return len(p), nil
}

// ReadFrame reads one frame.
func ReadFrame(r io.Reader) (byte, []byte, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(h[1:])
	if n > maxFrame {
		return 0, nil, fmt.Errorf("frame of %d bytes is too large", n)
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(r, p); err != nil {
		return 0, nil, err
	}
	return h[0], p, nil
}

// ParseResize decodes a FrameResize payload.
func ParseResize(p []byte) (width, height uint16, ok bool) {
	if len(p) != 4 {
		return 0, 0, false
	}
	return binary.BigEndian.Uint16(p[:2]), binary.BigEndian.Uint16(p[2:]), true
}

// ParseExit decodes a FrameExit payload.
func ParseExit(p []byte) Exit {
	var e Exit
	if err := json.Unmarshal(p, &e); err != nil {
		return Exit{Code: -1, Error: "bad exit frame: " + err.Error()}
	}
	return e
}

// YamuxConfig is the session configuration of both ends: keepalives
// every 20 s keep proxies in the path (a Cloudflare tunnel closes idle
// WebSockets after 100 s) from dropping a quiet session.
func YamuxConfig() *yamux.Config {
	c := yamux.DefaultConfig()
	c.KeepAliveInterval = 20 * time.Second
	c.ConnectionWriteTimeout = 30 * time.Second
	c.StreamOpenTimeout = 30 * time.Second
	c.LogOutput = io.Discard
	return c
}

// Conn makes a net.Conn of a WebSocket: binary messages carry the bytes.
func Conn(ws *websocket.Conn) net.Conn { return &wsConn{Conn: ws} }

type wsConn struct {
	*websocket.Conn
	rmu sync.Mutex
	r   io.Reader
	wmu sync.Mutex
}

func (c *wsConn) Read(p []byte) (int, error) {
	c.rmu.Lock()
	defer c.rmu.Unlock()
	for {
		if c.r == nil {
			typ, r, err := c.NextReader()
			if err != nil {
				return 0, err
			}
			if typ != websocket.BinaryMessage {
				continue
			}
			c.r = r
		}
		n, err := c.r.Read(p)
		if err == io.EOF {
			c.r = nil
			if n > 0 {
				return n, nil
			}
			continue
		}
		return n, err
	}
}

func (c *wsConn) Write(p []byte) (int, error) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if err := c.WriteMessage(websocket.BinaryMessage, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *wsConn) SetDeadline(t time.Time) error {
	if err := c.SetReadDeadline(t); err != nil {
		return err
	}
	return c.SetWriteDeadline(t)
}
