// uncontained-gateway is the public side of a control plane in a cluster: one
// HTTPS port that serves the console and passes everything else to
// uncontained-apiserver in the same pod.
//
//	uncontained-gateway serve    the port
//	uncontained-gateway enroll   keep the token of one machine in a file
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	if err := command(); err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}
}

func command() error {
	if len(os.Args) < 2 {
		usage()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	var run func(context.Context) error
	switch os.Args[1] {
	case "serve":
		var g gateway
		fs.StringVar(&g.listen, "listen", ":8443", "address of the HTTPS port")
		fs.StringVar(&g.backend, "backend", "https://127.0.0.1:6443", "URL of uncontained-apiserver")
		fs.StringVar(&g.dir, "data-dir", "", "the --data-dir of uncontained-apiserver, with serving.crt and serving.key")
		fs.StringVar(&g.caFile, "ca-file", "", "PEM file with the CA of uncontained-apiserver (default: ca.crt in --data-dir)")
		fs.StringVar(&g.tokenFile, "token-file", "", "file with the token of the administrator, with which /console/readyz checks that machines can join")
		fs.StringVar(&g.site, "site", "", "directory made by web/build.sh")
		fs.StringVar(&g.server, "server", "", "URL under which machines reach this port, for join links (default: the one in the browser)")
		fs.BoolVar(&g.trusted, "publicly-trusted", false, "machines see a publicly trusted certificate, so join links carry no CA")
		fs.StringVar(&g.secret, "token-hint", "", "where the administrator finds the token, shown when signing in")
		run = g.serve
	case "enroll":
		var e enroller
		fs.StringVar(&e.server, "server", "", "URL of the control plane")
		fs.StringVar(&e.caFile, "ca-file", "", "PEM file with its CA")
		fs.StringVar(&e.tokenFile, "token-file", "", "file with the token of the administrator")
		fs.StringVar(&e.name, "name", "", "name of the machine")
		fs.StringVar(&e.out, "out", "", "file for the token of the machine")
		fs.DurationVar(&e.every, "every", 10*time.Second, "how often to check that the token still works")
		run = e.run
	default:
		usage()
	}
	_ = fs.Parse(os.Args[2:])
	return run(ctx)
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: uncontained-gateway serve|enroll [flags]")
	os.Exit(2)
}
