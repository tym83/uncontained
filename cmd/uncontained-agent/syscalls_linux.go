//go:build linux && amd64

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// syscallsMain implements "uncontained-agent syscalls": which Linux system
// calls a program started by this agent may make. Each call runs in a child
// of its own with arguments that make it fail early; a child killed by
// SIGSYS means a seccomp filter (an Android app's) refuses the call, and a
// glibc program that makes it cannot run there. x86_64 numbers.
func syscallsMain(args []string) int {
	if len(args) == 1 {
		nr, _ := strconv.Atoi(args[0])
		bad := ^uintptr(0)
		syscall.RawSyscall6(uintptr(nr), bad, bad, 0, 0, 0, 0)
		return 0
	}
	calls := []struct {
		name string
		nr   int
	}{
		{"read", 0}, {"stat", 4}, {"lstat", 6}, {"poll", 7}, {"access", 21}, {"pipe", 22},
		{"select", 23}, {"dup2", 33}, {"alarm", 37}, {"getdents", 78}, {"rename", 82},
		{"mkdir", 83}, {"rmdir", 84}, {"creat", 85}, {"link", 86}, {"unlink", 87}, {"symlink", 88},
		{"readlink", 89}, {"chmod", 90}, {"chown", 92}, {"lchown", 94}, {"getpgrp", 111},
		{"utime", 132}, {"mknod", 133}, {"arch_prctl", 158}, {"time", 201}, {"epoll_create", 213},
		{"epoll_wait", 232}, {"utimes", 235}, {"inotify_init", 253}, {"set_robust_list", 273},
		{"signalfd", 282}, {"eventfd", 284}, {"prlimit64", 302}, {"getrandom", 318},
		{"memfd_create", 319}, {"statx", 332}, {"rseq", 334}, {"clone3", 435}, {"close_range", 436},
		{"openat2", 437}, {"faccessat2", 439}, {"epoll_pwait2", 441}, {"futex_waitv", 449},
	}
	var refused []string
	for _, c := range calls {
		err := exec.Command("/proc/self/exe", "syscalls", strconv.Itoa(c.nr)).Run()
		state := "allowed"
		if ee, ok := err.(*exec.ExitError); ok {
			if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				state = "killed by " + ws.Signal().String()
				if ws.Signal() == syscall.SIGSYS {
					refused = append(refused, c.name)
				}
			}
		}
		fmt.Printf("%-16s %3d %s\n", c.name, c.nr, state)
	}
	fmt.Printf("refused: %v\n", refused)
	return 0
}
