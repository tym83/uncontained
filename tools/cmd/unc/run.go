package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"

	"github.com/tym83/uncontained/tools/internal/ocirun"
)

// cmdRun pulls the variant for this host (or --platform), unpacks it and
// runs its entrypoint natively; wasip1/wasm variants run in wazero.
func cmdRun(args []string) error {
	fs := flag.NewFlagSet("image run", flag.ExitOnError)
	plat := fs.String("platform", "", "platform to pull (default: this host)")
	dir := fs.String("rootfs", "", "unpack here (default: a temp dir)")
	timeout := fs.Duration("timeout", 0, "stop the process after this long (0: wait)")
	report := fs.String("report", "", "append a JSON line with timings here")
	var envs multiFlag
	fs.Var(&envs, "env", "extra KEY=VALUE (repeatable)")
	fs.Parse(args)
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: unc image run [flags] REF [-- ARGS]")
	}
	ref, extra := fs.Arg(0), fs.Args()[1:]
	if len(extra) > 0 && extra[0] == "--" {
		extra = extra[1:]
	}
	p := ocirun.HostPlatform()
	if *plat != "" {
		var err error
		if p, err = ocirun.ParsePlatform(*plat); err != nil {
			return err
		}
	}
	t0 := time.Now()
	img, err := ocirun.Pull(ref, p)
	if err != nil {
		return err
	}
	rootfs := *dir
	if rootfs == "" {
		if rootfs, err = os.MkdirTemp("", "unc-rootfs-"); err != nil {
			return err
		}
	}
	if rootfs, err = filepath.Abs(rootfs); err != nil {
		return err
	}
	if err := ocirun.Unpack(img, rootfs); err != nil {
		return err
	}
	tPull := time.Since(t0)
	cf, err := img.ConfigFile()
	if err != nil {
		return err
	}
	rt := cf.Config.Labels["dev.uncontained.runtime"]
	if rt == "" {
		rt = "image"
	}
	fmt.Fprintf(os.Stderr, "unc: %s %s/%s runtime=%s unpacked to %s in %s\n", ref, cf.OS, cf.Architecture, rt, rootfs, tPull.Round(time.Millisecond))
	argv, env, err := ocirun.Command(cf, rootfs, extra)
	if err != nil {
		return err
	}
	env = append(env, envs...)
	ctx := context.Background()
	if *timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *timeout)
		defer cancel()
	}
	t1 := time.Now()
	var rss int64
	if cf.OS == "wasip1" {
		err = runWasm(ctx, rootfs, argv, env)
		rss = selfMaxRSSKiB()
	} else {
		var ps *os.ProcessState
		ps, err = runNative(ctx, cf, rootfs, argv, env)
		rss = maxRSSKiB(ps)
	}
	tRun := time.Since(t1)
	timedOut := ctx.Err() != nil
	if *report != "" {
		line, _ := json.Marshal(map[string]any{
			"ref": ref, "platform": cf.OS + "/" + cf.Architecture, "host": runtime.GOOS + "/" + runtime.GOARCH,
			"pullSeconds": tPull.Seconds(), "runSeconds": tRun.Seconds(), "timedOut": timedOut,
			"maxRSSKiB": rss,
			"error":     errString(err),
		})
		f, ferr := os.OpenFile(*report, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if ferr == nil {
			fmt.Fprintln(f, string(line))
			f.Close()
		}
	}
	if timedOut {
		fmt.Fprintf(os.Stderr, "unc: stopped after %s (still running: ok for servers)\n", *timeout)
		return nil
	}
	return err
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// runNative merges the image env with the host's: PATH entries of the
// image are mapped into the rootfs and put in front of the host PATH.
func runNative(ctx context.Context, cf *v1.ConfigFile, rootfs string, argv, env []string) (*os.ProcessState, error) {
	merged := map[string]string{}
	order := []string{}
	set := func(kv string) {
		k, v, _ := strings.Cut(kv, "=")
		if _, ok := merged[strings.ToUpper(k)]; !ok {
			order = append(order, k)
		}
		merged[strings.ToUpper(k)] = k + "=" + v
	}
	for _, kv := range os.Environ() {
		set(kv)
	}
	hostPath := os.Getenv("PATH")
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if strings.EqualFold(k, "PATH") {
			var dirs []string
			for _, d := range strings.FieldsFunc(v, func(r rune) bool { return r == ':' || r == ';' }) {
				if len(d) == 1 { // a drive letter split off "C:\..."
					continue
				}
				dirs = append(dirs, ocirun.HostPath(rootfs, d))
			}
			dirs = append(dirs, hostPath)
			v = strings.Join(dirs, string(os.PathListSeparator))
			kv = "PATH=" + v
		}
		set(kv)
	}
	var full []string
	for _, k := range order {
		full = append(full, merged[strings.ToUpper(k)])
	}
	bin := argv[0]
	if !filepath.IsAbs(bin) {
		if lp, err := lookIn(bin, merged["PATH"]); err == nil {
			bin = lp
		}
	}
	args := argv[1:]
	if cf.OS == "linux" && (runtime.GOOS == "linux" || runtime.GOOS == "android") {
		bin, args = ocirun.ViaLoader(rootfs, bin, args)
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = full
	cmd.Dir = rootfs
	if wd := cf.Config.WorkingDir; wd != "" {
		cmd.Dir = ocirun.HostPath(rootfs, wd)
		os.MkdirAll(cmd.Dir, 0o755)
	}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	fmt.Fprintf(os.Stderr, "unc: exec %s %s\n", bin, strings.Join(args, " "))
	err := cmd.Run()
	return cmd.ProcessState, err
}

func lookIn(bin, pathKV string) (string, error) {
	_, v, _ := strings.Cut(pathKV, "=")
	for _, d := range filepath.SplitList(v) {
		for _, ext := range []string{"", ".exe", ".cmd", ".bat"} {
			p := filepath.Join(d, bin+ext)
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				return p, nil
			}
		}
	}
	return "", os.ErrNotExist
}

// runWasm runs a wasip1 module with the rootfs pre-opened as "/".
func runWasm(ctx context.Context, rootfs string, argv, env []string) error {
	wasm, err := os.ReadFile(argv[0])
	if err != nil {
		return err
	}
	// the compiler where wazero has one (amd64 and arm64 on Linux, macOS,
	// Windows and FreeBSD), as the agent does; UNC_WASM_INTERPRETER=1
	// forces the interpreter
	rc, mode := wazero.NewRuntimeConfig(), "default"
	if os.Getenv("UNC_WASM_INTERPRETER") == "1" {
		rc, mode = wazero.NewRuntimeConfigInterpreter(), "interpreter"
	}
	rt := wazero.NewRuntimeWithConfig(ctx, rc)
	defer rt.Close(ctx)
	wasi_snapshot_preview1.MustInstantiate(ctx, rt)
	rel, _ := filepath.Rel(rootfs, argv[0])
	cfg := wazero.NewModuleConfig().
		WithStdout(os.Stdout).WithStderr(os.Stderr).WithStdin(os.Stdin).
		WithArgs(append([]string{"/" + filepath.ToSlash(rel)}, argv[1:]...)...).
		WithFSConfig(wazero.NewFSConfig().WithDirMount(rootfs, "/")).
		WithSysWalltime().WithSysNanotime().WithRandSource(rand.Reader)
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if k == "PATH" || k == "UNC_ROOTFS" {
			continue
		}
		cfg = cfg.WithEnv(k, v)
	}
	fmt.Fprintf(os.Stderr, "unc: wazero (%s) %s %s\n", mode, argv[0], strings.Join(argv[1:], " "))
	_, err = rt.InstantiateWithConfig(ctx, wasm, cfg)
	if ee, ok := err.(*sys.ExitError); ok && ee.ExitCode() == 0 {
		return nil
	}
	return err
}
