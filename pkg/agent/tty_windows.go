package agent

import (
	"errors"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// startTTY starts cmd attached to a new pseudo console (ConPTY, Windows 10
// 1809 and later): the console host renders the program's console as
// terminal output with escape sequences and turns what is written into
// console input. os/exec cannot pass a pseudo console, so the process is
// created here and handed to cmd as an os.Process for cmd.Wait.
func startTTY(cmd *exec.Cmd, width, height uint16) (ttyProc, error) {
	if width == 0 || height == 0 {
		width, height = 80, 25
	}
	var inR, inW, outR, outW windows.Handle
	if err := windows.CreatePipe(&inR, &inW, nil, 0); err != nil {
		return nil, err
	}
	if err := windows.CreatePipe(&outR, &outW, nil, 0); err != nil {
		windows.CloseHandle(inR)
		windows.CloseHandle(inW)
		return nil, err
	}
	var hpc windows.Handle
	err := windows.CreatePseudoConsole(windows.Coord{X: int16(width), Y: int16(height)}, inR, outW, 0, &hpc)
	// The console host keeps its own copies of its ends.
	windows.CloseHandle(inR)
	windows.CloseHandle(outW)
	if err != nil {
		windows.CloseHandle(inW)
		windows.CloseHandle(outR)
		return nil, err
	}
	t := &winTTY{hpc: hpc, in: os.NewFile(uintptr(inW), "conpty-in"), out: os.NewFile(uintptr(outR), "conpty-out")}
	if err := t.start(cmd); err != nil {
		t.Exited()
		t.Close()
		return nil, err
	}
	return t, nil
}

func (t *winTTY) start(cmd *exec.Cmd) error {
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return err
	}
	defer attrs.Delete()
	// The attribute's value is the console handle itself.
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, *(*unsafe.Pointer)(unsafe.Pointer(&t.hpc)), unsafe.Sizeof(t.hpc)); err != nil {
		return err
	}
	si := &windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(*si))
	// Without this the child takes the agent's own standard handles (a
	// log file, a pipe) instead of the pseudo console's: invalid handles
	// make the console runtime give it the console's.
	si.Flags |= windows.STARTF_USESTDHANDLES
	si.StdInput, si.StdOutput, si.StdErr = windows.InvalidHandle, windows.InvalidHandle, windows.InvalidHandle
	cmdline, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{cmd.Path}, cmd.Args[1:]...)))
	if err != nil {
		return err
	}
	var dir *uint16
	if cmd.Dir != "" {
		if dir, err = windows.UTF16PtrFromString(cmd.Dir); err != nil {
			return err
		}
	}
	// The environment block: NUL-terminated strings, then one more NUL.
	var envBlock *uint16
	if len(cmd.Env) > 0 {
		var b []uint16
		for _, e := range cmd.Env {
			u, err := windows.UTF16FromString(e) // with its NUL
			if err != nil {
				return errors.New("environment contains a NUL byte")
			}
			b = append(b, u...)
		}
		b = append(b, 0)
		envBlock = &b[0]
	}
	app, err := windows.UTF16PtrFromString(cmd.Path)
	if err != nil {
		return err
	}
	var pi windows.ProcessInformation
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT)
	if err := windows.CreateProcess(app, cmdline, nil, nil, false, flags, envBlock, dir, &si.StartupInfo, &pi); err != nil {
		return err
	}
	defer windows.CloseHandle(pi.Thread)
	defer windows.CloseHandle(pi.Process)
	p, err := os.FindProcess(int(pi.ProcessId))
	if err != nil {
		return err
	}
	cmd.Process = p
	return nil
}

type winTTY struct {
	hpc     windows.Handle
	in, out *os.File
	once    sync.Once
	last    atomic.Int64 // time of the last output, UnixNano
}

func (t *winTTY) Read(p []byte) (int, error) {
	n, err := t.out.Read(p)
	if n > 0 {
		t.last.Store(time.Now().UnixNano())
	}
	return n, err
}
func (t *winTTY) Write(p []byte) (int, error) { return t.in.Write(p) }

func (t *winTTY) Resize(width, height uint16) error {
	return windows.ResizePseudoConsole(t.hpc, windows.Coord{X: int16(width), Y: int16(height)})
}

// Exited closes the pseudo console, which ends the output pipe. The
// console host renders the program's last output after the program has
// exited, and closing the console earlier drops it: first wait until the
// output has been quiet for a moment (at most three seconds).
func (t *winTTY) Exited() {
	t.once.Do(func() {
		t.last.Store(time.Now().UnixNano())
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
			if time.Since(time.Unix(0, t.last.Load())) > 300*time.Millisecond {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		windows.ClosePseudoConsole(t.hpc)
	})
}

func (t *winTTY) Close() error {
	t.Exited()
	t.in.Close()
	return t.out.Close()
}
