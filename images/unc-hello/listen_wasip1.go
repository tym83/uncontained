//go:build wasip1

package main

import (
	"errors"
	"net"
	"os"
	"strconv"
)

// WASI preview 1 has no socket creation. A host that pre-opens a listening
// socket (wasmtime --tcplisten, wasmedge) passes it as a file descriptor;
// UNC_LISTEN_FD names it. Without one the module prints its answer and exits.
var canListen = os.Getenv("UNC_LISTEN_FD") != ""

func listen(string) (net.Listener, error) {
	fd, err := strconv.Atoi(os.Getenv("UNC_LISTEN_FD"))
	if err != nil {
		return nil, errors.New("UNC_LISTEN_FD is not a number")
	}
	return net.FileListener(os.NewFile(uintptr(fd), "listener"))
}
