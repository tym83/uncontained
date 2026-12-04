package agent

import (
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// pushTermModules makes the slave side of a pty a terminal, as pts(4D)
// asks: ptem, ldterm and ttcompat. creack/pty means to push them, but its
// I_FIND gets a name without the terminating NUL, fails, and the push is
// skipped, so programs on the pty see no terminal.
func pushTermModules(t *os.File) error {
	fd := int(t.Fd())
	if _, err := unix.IoctlGetTermios(fd, unix.TCGETS); err == nil {
		return nil
	}
	for _, mod := range []string{"ptem", "ldterm", "ttcompat"} {
		name := append([]byte(mod), 0)
		err := unix.IoctlSetInt(fd, unix.I_PUSH, int(uintptr(unsafe.Pointer(&name[0]))))
		runtime.KeepAlive(name)
		if err != nil {
			return &os.PathError{Op: "I_PUSH " + mod, Path: t.Name(), Err: err}
		}
	}
	return nil
}
