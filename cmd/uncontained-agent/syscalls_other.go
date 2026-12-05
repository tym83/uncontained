//go:build !(linux && amd64)

package main

import (
	"fmt"
	"os"
)

func syscallsMain([]string) int {
	fmt.Fprintln(os.Stderr, "uncontained-agent syscalls: linux/amd64 and android/amd64 only")
	return 2
}
