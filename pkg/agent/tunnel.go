//go:build !js

package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hashicorp/yamux"

	"github.com/tym83/uncontained/pkg/kube"
	"github.com/tym83/uncontained/pkg/tunnel"
)

// tunnelLoop keeps the reverse tunnel to the node provider open (see
// pkg/tunnel): the machine opens it through the core with its own token,
// so that exec, attach and port forwarding reach it behind NAT without an
// inbound port.
func (a *Agent) tunnelLoop(ctx context.Context) {
	b := kube.Backoff{Min: time.Second, Max: 30 * time.Second}
	lastErr := ""
	for ctx.Err() == nil {
		start := time.Now()
		err := a.tunnelOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		msg := fmt.Sprint(err)
		// A core without the provider answers 404 or 503 on every try:
		// say so once.
		if msg != lastErr {
			a.o.Logf("tunnel: %v", err)
			lastErr = msg
		}
		if time.Since(start) > time.Minute {
			b.Reset()
		}
		kube.Sleep(ctx, b.Next())
	}
}

func (a *Agent) tunnelOnce(ctx context.Context) error {
	u, err := url.Parse(a.c.Server + tunnel.Path(a.o.Name))
	if err != nil {
		return err
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	}
	// The client's TLS configuration offers HTTP/2, which has no
	// upgrade: the WebSocket handshake needs HTTP/1.1.
	tc := a.c.TLS.Clone()
	tc.NextProtos = []string{"http/1.1"}
	d := websocket.Dialer{
		TLSClientConfig:  tc,
		Proxy:            http.ProxyFromEnvironment,
		HandshakeTimeout: 20 * time.Second,
		ReadBufferSize:   32 << 10,
		WriteBufferSize:  32 << 10,
	}
	ws, resp, err := d.DialContext(ctx, u.String(), a.c.Header())
	if err != nil {
		if resp != nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			resp.Body.Close()
			return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(body)))
		}
		return err
	}
	sess, err := yamux.Server(tunnel.Conn(ws), tunnel.YamuxConfig())
	if err != nil {
		ws.Close()
		return err
	}
	defer sess.Close()
	go func() {
		<-ctx.Done()
		sess.Close()
	}()
	a.o.Logf("tunnel open: exec, attach and port forwarding reach this machine")
	for {
		st, err := sess.AcceptStream()
		if err != nil {
			if errors.Is(err, yamux.ErrSessionShutdown) || errors.Is(err, io.EOF) {
				return errors.New("tunnel closed")
			}
			return err
		}
		go a.serveStream(ctx, st)
	}
}

func (a *Agent) serveStream(ctx context.Context, st *yamux.Stream) {
	defer st.Close()
	_ = st.SetReadDeadline(time.Now().Add(30 * time.Second))
	req, err := tunnel.ReadRequest(st)
	_ = st.SetReadDeadline(time.Time{})
	if err != nil {
		return
	}
	switch req.Op {
	case tunnel.OpExec:
		a.serveExec(ctx, req, st)
	case tunnel.OpAttach:
		a.serveAttach(ctx, req, st)
	case tunnel.OpPortForward:
		a.servePortForward(ctx, req, st)
	default:
		_ = tunnel.NewFrameWriter(st).Exit(-1, fmt.Errorf("unknown operation %q", req.Op))
	}
}
