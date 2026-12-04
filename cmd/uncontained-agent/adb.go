package main

import (
	"flag"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/tym83/uncontained/pkg/adb"
)

// adbMain implements "uncontained-agent adb pair|exec": the Android app
// uses it to pair with Wireless debugging once and to start its helper as
// the shell user.
func adbMain(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: uncontained-agent adb pair|exec [flags]")
		return 2
	}
	fs := flag.NewFlagSet("adb "+args[0], flag.ExitOnError)
	host := fs.String("host", "127.0.0.1", "adbd address")
	port := fs.Int("port", 0, "pairing port (pair) or Wireless debugging port (exec)")
	code := fs.String("code", "", "pairing code shown by Wireless debugging (pair)")
	keyDir := fs.String("key-dir", "", "directory that keeps the adb key")
	name := fs.String("name", "uncontained", "name shown in the list of paired devices (pair)")
	timeout := fs.Duration("timeout", 30*time.Second, "how long the command may run (exec)")
	_ = fs.Parse(args[1:])
	if *port == 0 || *keyDir == "" {
		fmt.Fprintln(os.Stderr, "need -port and -key-dir")
		return 2
	}
	key, err := adb.LoadOrCreateKey(*keyDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	addr := net.JoinHostPort(*host, strconv.Itoa(*port))
	switch args[0] {
	case "pair":
		if err := adb.Pair(addr, strings.TrimSpace(*code), key, *name); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println("paired")
	case "exec":
		c, err := adb.Dial(addr, key)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 3
		}
		defer c.Close()
		out, err := c.Exec(strings.Join(fs.Args(), " "), *timeout)
		os.Stdout.Write(out)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	default:
		fmt.Fprintln(os.Stderr, "unknown adb command", args[0])
		return 2
	}
	return 0
}
