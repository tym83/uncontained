// Command sysprobe tells which Linux system calls the current process may
// make: each call runs in a child of its own, with harmless arguments, and
// a child killed by SIGSYS means a seccomp filter refused the call. Run as
// a Program of the Android app, it lists what the app's filter forbids to
// the programs of container images (x86_64 numbers).
package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

var calls = []struct {
	name string
	nr   uintptr
}{
	{"read", 0}, {"stat", 4}, {"lstat", 6}, {"poll", 7}, {"access", 21}, {"pipe", 22},
	{"select", 23}, {"dup2", 33}, {"alarm", 37},
	{"getdents", 78}, {"rename", 82}, {"mkdir", 83}, {"rmdir", 84}, {"creat", 85}, {"link", 86},
	{"unlink", 87}, {"symlink", 88}, {"readlink", 89}, {"chmod", 90}, {"chown", 92}, {"lchown", 94},
	{"getpgrp", 111}, {"utime", 132}, {"mknod", 133}, {"arch_prctl", 158}, {"time", 201},
	{"epoll_wait", 232}, {"utimes", 235}, {"inotify_init", 253}, {"set_robust_list", 273},
	{"epoll_create", 213}, {"eventfd", 284}, {"signalfd", 282}, {"prlimit64", 302},
	{"getrandom", 318}, {"memfd_create", 319}, {"statx", 332}, {"rseq", 334}, {"clone3", 435},
	{"close_range", 436}, {"openat2", 437}, {"faccessat2", 439}, {"epoll_pwait2", 441},
	{"futex_waitv", 449},
}

func main() {
	if len(os.Args) == 2 {
		nr, _ := strconv.Atoi(os.Args[1])
		// arguments that make the call fail early (bad pointers, -1 fds)
		bad := ^uintptr(0)
		syscall.RawSyscall6(uintptr(nr), bad, bad, 0, 0, 0, 0)
		os.Exit(0)
	}
	var refused []string
	for _, c := range calls {
		cmd := exec.Command(os.Args[0], strconv.Itoa(int(c.nr)))
		err := cmd.Run()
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
}
