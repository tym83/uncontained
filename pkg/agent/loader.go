//go:build !js

package agent

import (
	"debug/elf"
	"os"
	"path/filepath"
	"strings"
)

// viaLoader runs a dynamically linked Linux program of a rootfs through the
// rootfs's own glibc loader when the host does not have that loader at the
// path the program names (Android, or a Linux of another libc): the same
// kernel then runs the program with the image's libraries, without a
// chroot. Other programs come back unchanged.
func viaLoader(rootfs, bin string, args []string) (string, []string) {
	f, err := elf.Open(bin)
	if err != nil {
		return bin, args
	}
	defer f.Close()
	interp := ""
	for _, p := range f.Progs {
		if p.Type == elf.PT_INTERP {
			b := make([]byte, p.Filesz)
			if _, err := p.ReadAt(b, 0); err == nil {
				interp = strings.TrimRight(string(b), "\x00")
			}
		}
	}
	// only glibc's loader takes --library-path and --argv0
	if interp == "" || !strings.HasPrefix(filepath.Base(interp), "ld-linux") {
		return bin, args
	}
	if _, err := os.Stat(interp); err == nil {
		return bin, args
	}
	loader := inRoot(rootfs, interp)
	if _, err := os.Stat(loader); err != nil {
		return bin, args
	}
	var dirs []string
	for _, d := range []string{"lib/x86_64-linux-gnu", "usr/lib/x86_64-linux-gnu", "lib/aarch64-linux-gnu",
		"usr/lib/aarch64-linux-gnu", "lib64", "usr/lib64", "lib", "usr/lib", "usr/local/lib"} {
		if fi, err := os.Stat(filepath.Join(rootfs, d)); err == nil && fi.IsDir() {
			dirs = append(dirs, filepath.Join(rootfs, d))
		}
	}
	return loader, append([]string{"--library-path", strings.Join(dirs, ":"), "--argv0", bin, bin}, args...)
}

// inRoot resolves a path inside rootfs, following symbolic links with
// absolute targets (/lib64/ld-linux-x86-64.so.2 -> /lib/x86_64-linux-gnu/...)
// against rootfs rather than the host.
func inRoot(rootfs, p string) string {
	cur := filepath.Join(rootfs, p)
	for i := 0; i < 16; i++ {
		t, err := os.Readlink(cur)
		if err != nil {
			return cur
		}
		if filepath.IsAbs(t) {
			cur = filepath.Join(rootfs, t)
		} else {
			cur = filepath.Join(filepath.Dir(cur), t)
		}
	}
	return cur
}
