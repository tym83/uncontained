package tunnel

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/hashicorp/yamux"
)

func TestRequestAndFrames(t *testing.T) {
	var b bytes.Buffer
	if err := WriteRequest(&b, Request{Op: OpExec, Namespace: "ns", Run: "p-c", Command: []string{"sh", "-c", "exit 3"}, TTY: true}); err != nil {
		t.Fatal(err)
	}
	fw := NewFrameWriter(&b)
	_, _ = fw.Writer(FrameStdout).Write([]byte("hello"))
	_ = fw.Resize(120, 40)
	_ = fw.Exit(3, nil)

	req, err := ReadRequest(&b)
	if err != nil || req.Op != OpExec || req.Run != "p-c" || len(req.Command) != 3 || !req.TTY {
		t.Fatalf("request %+v, %v", req, err)
	}
	typ, p, err := ReadFrame(&b)
	if err != nil || typ != FrameStdout || string(p) != "hello" {
		t.Fatalf("stdout frame %d %q %v", typ, p, err)
	}
	typ, p, _ = ReadFrame(&b)
	if w, h, ok := ParseResize(p); typ != FrameResize || !ok || w != 120 || h != 40 {
		t.Fatalf("resize frame %d %v", typ, p)
	}
	typ, p, _ = ReadFrame(&b)
	if e := ParseExit(p); typ != FrameExit || e.Code != 3 || e.Error != "" {
		t.Fatalf("exit frame %d %+v", typ, e)
	}
	if _, _, err := ReadFrame(&b); err != io.EOF {
		t.Fatalf("want EOF, got %v", err)
	}
}

// A yamux session over a WebSocket carries a stream both ways.
func TestYamuxOverWebSocket(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		sess, err := yamux.Server(Conn(ws), YamuxConfig())
		if err != nil {
			return
		}
		st, err := sess.Accept()
		if err != nil {
			return
		}
		b, _ := io.ReadAll(st)
		_, _ = st.Write([]byte(strings.ToUpper(string(b))))
		st.Close()
	}))
	defer srv.Close()
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := yamux.Client(Conn(ws), YamuxConfig())
	if err != nil {
		t.Fatal(err)
	}
	st, err := sess.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = st.Write([]byte(strings.Repeat("ab", 100000)))
	st.Close() // half-close: the answer still comes back
	got, err := io.ReadAll(st)
	if err != nil || string(got) != strings.Repeat("AB", 100000) {
		t.Fatalf("got %d bytes, %v", len(got), err)
	}
	var _ net.Conn = Conn(ws)
}
