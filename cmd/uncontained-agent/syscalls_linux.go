//go:build linux && amd64

package main

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

// syscallsMain implements "uncontained-agent syscalls": which Linux system
// calls a program started by this agent may make. Each call runs in a child
// of its own with arguments that make it fail early; a child killed by
// SIGSYS means a seccomp filter (an Android app's) refuses the call, and a
// glibc program that makes it cannot run there. It tries every x86_64 number
// up to 462 and prints the refused ones.
func syscallsMain(args []string) int {
	if len(args) == 1 {
		nr, _ := strconv.Atoi(args[0])
		bad := ^uintptr(0)
		syscall.RawSyscall6(uintptr(nr), bad, bad, 0, 0, 0, 0)
		return 0
	}
	var refused []int
	for nr := 0; nr <= 462; nr++ {
		// A call that blocks (pause) is cut off after a few seconds.
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		out, err := exec.CommandContext(ctx, "/proc/self/exe", "syscalls", strconv.Itoa(nr)).CombinedOutput()
		cancel()
		// Android's filter traps (SECCOMP_RET_TRAP) with a SIGSYS that the Go
		// runtime catches: the child then exits with "SIGSYS: bad system call"
		// instead of dying of the signal, as a glibc program does.
		killed := false
		if ee, ok := err.(*exec.ExitError); ok {
			ws, ok := ee.Sys().(syscall.WaitStatus)
			killed = ok && ws.Signaled() && ws.Signal() == syscall.SIGSYS
		}
		if killed || bytes.Contains(out, []byte("SIGSYS")) {
			refused = append(refused, nr)
		}
	}
	fmt.Printf("refused: %v\n", refused)
	return 0
}
