//go:build js && !console

package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"syscall/js"
	"time"

	"k8s.io/client-go/rest"

	"github.com/tym83/uncontained/internal/controller"
	"github.com/tym83/uncontained/internal/labcp"
)

func init() { local = controlPlane }

func controlPlane(ctx context.Context, server string) (http.RoundTripper, string, error) {
	s, err := labcp.New()
	if err != nil {
		return nil, "", err
	}
	cfg := &rest.Config{Host: server, BearerToken: labcp.Admin, Transport: s.Transport(), QPS: 100, Burst: 200}
	go func() { _ = controller.Run(ctx, cfg, controller.Options{Resync: time.Second}) }()
	js.Global().Set("uncontainedServe", js.FuncOf(func(_ js.Value, a []js.Value) any { return serve(ctx, s, a[0], a[1], a[2], a[3]) }))
	return s.Transport(), labcp.Admin, nil
}

// serve answers one request of an agent, which runs in another worker.
func serve(ctx context.Context, h http.Handler, request, head, data, end js.Value) any {
	ctx, stop := context.WithCancel(ctx)
	var body []byte
	if b := request.Get("body"); b.Truthy() {
		body = make([]byte, b.Length())
		js.CopyBytesToGo(body, b)
	}
	r, err := http.NewRequestWithContext(ctx, request.Get("method").String(), request.Get("url").String(), bytes.NewReader(body))
	if err != nil {
		stop()
		head.Invoke(http.StatusBadRequest, map[string]any{})
		end.Invoke()
		return nil
	}
	headers := request.Get("headers")
	for i := range headers.Length() {
		r.Header.Add(headers.Index(i).Index(0).String(), headers.Index(i).Index(1).String())
	}
	go func() {
		defer stop()
		w := &writer{headers: http.Header{}, head: head, data: data}
		h.ServeHTTP(w, r)
		w.WriteHeader(http.StatusOK)
		end.Invoke()
	}()
	var cancel js.Func
	cancel = js.FuncOf(func(js.Value, []js.Value) any {
		cancel.Release()
		stop()
		return nil
	})
	return cancel
}

type writer struct {
	headers    http.Header
	head, data js.Value
	started    bool
}

var _ io.Writer = (*writer)(nil)

func (w *writer) Header() http.Header { return w.headers }

func (w *writer) WriteHeader(code int) {
	if w.started {
		return
	}
	w.started = true
	out := map[string]any{}
	for k, v := range w.headers {
		out[k] = strings.Join(v, ", ")
	}
	w.head.Invoke(code, out)
}

func (w *writer) Write(b []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	array := js.Global().Get("Uint8Array").New(len(b))
	js.CopyBytesToJS(array, b)
	w.data.Invoke(array)
	return len(b), nil
}

func (w *writer) Flush() { w.WriteHeader(http.StatusOK) }
