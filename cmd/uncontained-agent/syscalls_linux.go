//go:build linux && amd64

package main

import (
	"context"
	"fmt"
	"os/exec"
	"os/signal"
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
		// Android's filter traps (SECCOMP_RET_TRAP): the Go runtime would catch
		// the SIGSYS and exit with code 2. With the signal ignored the kernel
		// restores the default action and the child dies of SIGSYS, as a glibc
		// program does.
		signal.Ignore(syscall.SIGSYS)
		bad := ^uintptr(0)
		syscall.RawSyscall6(uintptr(nr), bad, bad, 0, 0, 0, 0)
		return 0
	}
	var refused []int
	for nr := 0; nr <= 462; nr++ {
		// A call that blocks (pause) is cut off after a few seconds.
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err := exec.CommandContext(ctx, "/proc/self/exe", "syscalls", strconv.Itoa(nr)).Run()
		cancel()
		if ee, ok := err.(*exec.ExitError); ok {
			if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() && ws.Signal() == syscall.SIGSYS {
				refused = append(refused, nr)
			}
		}
	}
	fmt.Printf("refused: %v\n", refused)
	return 0
}
