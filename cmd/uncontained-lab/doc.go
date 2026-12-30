//go:build !js

// uncontained-lab is a program for a web worker; see main.go.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "uncontained-lab runs in a browser: build it with GOOS=js GOARCH=wasm, or run web/build.sh")
	os.Exit(2)
}
