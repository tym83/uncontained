package labcp

import (
	"fmt"
	"io"
	"net/http"
	"sync"
)

// Transport sends the requests of an http.Client to the server in the same
// process, answers of a watch included.
func (s *Server) Transport() http.RoundTripper { return transport{s} }

type transport struct{ handler http.Handler }

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body == nil {
		r = r.Clone(r.Context())
		r.Body = http.NoBody
	}
	body, out := io.Pipe()
	w := &pipeWriter{out: out, header: http.Header{}, started: make(chan struct{})}
	go func() {
		t.handler.ServeHTTP(w, r)
		w.WriteHeader(http.StatusOK)
		_ = out.Close()
	}()
	select {
	case <-w.started:
	case <-r.Context().Done():
		_ = body.CloseWithError(r.Context().Err())
		return nil, r.Context().Err() //nolint:wrapcheck // url.Error.Timeout asserts the type of what a RoundTripper returns
	}
	stop := make(chan struct{})
	go func() {
		select {
		case <-r.Context().Done():
			_ = body.CloseWithError(r.Context().Err())
		case <-stop:
		}
	}()
	return &http.Response{
		Status: http.StatusText(w.code), StatusCode: w.code, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: w.header, Body: &pipeBody{body, stop, sync.Once{}}, ContentLength: -1, Request: r,
	}, nil
}

type pipeBody struct {
	*io.PipeReader
	stop chan struct{}
	once sync.Once
}

func (b *pipeBody) Close() error {
	b.once.Do(func() { close(b.stop) })
	if err := b.PipeReader.Close(); err != nil {
		return fmt.Errorf("close the answer: %w", err)
	}
	return nil
}

type pipeWriter struct {
	out     *io.PipeWriter
	header  http.Header
	code    int
	once    sync.Once
	started chan struct{}
}

func (w *pipeWriter) Header() http.Header { return w.header }

func (w *pipeWriter) WriteHeader(code int) {
	w.once.Do(func() {
		w.code = code
		w.header = w.header.Clone()
		close(w.started)
	})
}

func (w *pipeWriter) Write(b []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	n, err := w.out.Write(b)
	if err != nil {
		return n, fmt.Errorf("write the answer: %w", err)
	}
	return n, nil
}

func (w *pipeWriter) Flush() { w.WriteHeader(http.StatusOK) }
