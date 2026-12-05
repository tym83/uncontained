// oidc-proxy forwards plain HTTP from a local client to a control plane,
// setting the Authorization header from a token file that is re-read on
// every request. The stand-agent workflow uses it for the Android emulator:
// the app's agent talks to http://10.0.2.2:<port> and the runner adds its
// GitHub OIDC token, so no long-lived token is handed to the emulator.
//
//	oidc-proxy -listen 127.0.0.1:18443 -target https://cp.example.com -token-file token
package main

import (
	"flag"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:18443", "address to listen on")
	target := flag.String("target", "", "control plane URL")
	tokenFile := flag.String("token-file", "", "file with the bearer token")
	flag.Parse()
	u, err := url.Parse(*target)
	if err != nil || u.Host == "" || *tokenFile == "" {
		log.Fatal("need -target URL and -token-file")
	}
	p := httputil.NewSingleHostReverseProxy(u)
	p.FlushInterval = -1 // watches stream
	inner := p.Director
	p.Director = func(r *http.Request) {
		inner(r)
		r.Host = u.Host
		if b, err := os.ReadFile(*tokenFile); err == nil {
			r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(b)))
		}
	}
	log.Printf("forwarding %s to %s", *listen, u)
	log.Fatal(http.ListenAndServe(*listen, p))
}
