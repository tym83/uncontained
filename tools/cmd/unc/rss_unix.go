//go:build unix

package main

import (
	"os"
	"runtime"
	"syscall"
)

// maxRSSKiB is the peak resident memory of a finished child process in KiB,
// or 0 when the system does not report it (illumos leaves ru_maxrss empty).
func maxRSSKiB(ps *os.ProcessState) int64 {
	if ps == nil {
		return 0
	}
	ru, ok := ps.SysUsage().(*syscall.Rusage)
	if !ok {
		return 0
	}
	return kib(int64(ru.Maxrss))
}

// selfMaxRSSKiB is the peak resident memory of unc itself, which is where a
// wasm module runs.
func selfMaxRSSKiB() int64 {
	var ru syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &ru) != nil {
		return 0
	}
	return kib(int64(ru.Maxrss))
}

// kib: ru_maxrss is in bytes on macOS and in KiB elsewhere.
func kib(v int64) int64 {
	if runtime.GOOS == "darwin" || runtime.GOOS == "ios" {
		return v / 1024
	}
	return v
}
