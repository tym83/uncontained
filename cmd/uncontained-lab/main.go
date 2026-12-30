//go:build js

// uncontained-lab runs in a web worker behind the project's web pages. It is
// the kubectl of the lab and of the console, and in the lab it is also the
// control plane: internal/labcp with the project's own controller. Built with
// the tag "console" it has no control plane and talks to a real one.
//
//	$UNC_SERVER  URL of the control plane, for requests and join links
//	$UNC_TOKEN   bearer token of the administrator
//	$UNC_CA      PEM bundle for join links; empty when the certificate is
//	             publicly trusted
//
// It sets functions on globalThis and then calls uncontainedReady():
//
//	uncontainedKubectl(args, files, print(text, stream)): Promise of the exit code
//	uncontainedServe({method, url, headers, body}, head(status, headers), data(bytes), end()): cancel()
package main

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"syscall/js"
	"time"

	"github.com/tym83/uncontained/internal/webctl"
	"github.com/tym83/uncontained/pkg/kube"
)

// local starts a control plane in this process and returns what sends
// requests to it. It is nil in the console.
var local func(ctx context.Context, server string) (http.RoundTripper, string, error)

func main() {
	ctx := context.Background()
	server, token := os.Getenv("UNC_SERVER"), os.Getenv("UNC_TOKEN")
	client := &http.Client{Timeout: 30 * time.Second}
	if local != nil {
		transport, admin, err := local(ctx, server)
		if err != nil {
			fmt.Fprintln(os.Stderr, "control plane:", err)
			os.Exit(1)
		}
		client.Transport, token = transport, admin
	}
	env := webctl.Env{Client: &kube.Client{Server: server, Token: token, HTTP: client}, Server: server, CA: []byte(os.Getenv("UNC_CA"))}
	js.Global().Set("uncontainedKubectl", js.FuncOf(func(_ js.Value, a []js.Value) any { return kubectl(ctx, env, a[0], a[1], a[2]) }))
	js.Global().Call("uncontainedReady")
	select {}
}

func kubectl(ctx context.Context, env webctl.Env, args, files, printer js.Value) any {
	line := make([]string, args.Length())
	for i := range line {
		line[i] = args.Index(i).String()
	}
	env.Read = func(name string) ([]byte, error) {
		if v := files.Get(name); v.Type() == js.TypeString {
			return []byte(v.String()), nil
		}
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	env.Out, env.Err = output{printer, "out"}, output{printer, "err"}
	var run js.Func
	run = js.FuncOf(func(_ js.Value, p []js.Value) any {
		run.Release()
		go func() { p[0].Invoke(webctl.Run(ctx, env, line)) }()
		return nil
	})
	return js.Global().Get("Promise").New(run)
}

type output struct {
	print  js.Value
	stream string
}

func (o output) Write(b []byte) (int, error) {
	o.print.Invoke(string(b), o.stream)
	return len(b), nil
}
