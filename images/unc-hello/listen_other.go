//go:build !wasip1

package main

import "net"

const canListen = true

func listen(addr string) (net.Listener, error) { return listenTCP(addr) }
