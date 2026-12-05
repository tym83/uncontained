//go:build !js

package agent

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
)

// The image driver runs the variant of a multi-platform OCI image built
// for this machine's own OS and architecture: it pulls the variant,
// unpacks its layers into a directory and starts the entrypoint there, as
// root in a chroot (Linux, illumos) or a jail (FreeBSD), otherwise as a
// process group ("container:<os>/<arch>;isolation=<kind>", see
// image_<os>.go). Images follow the rules in docs/interfaces.md
// ("Multi-OS images").

// Plan 9 has no symbolic or hard links: links in a layer become copies of
// their targets once all layers are unpacked (see unpackLinks).

func init() {
	drivers = append([]Driver{imageDriver{}}, drivers...)
}

type imageDriver struct{}

func (imageDriver) Name() string { return "image" }
func (imageDriver) Capabilities(a *Agent) []string {
	if !execSupported || a.o.DisableExec {
		return nil
	}
	return []string{"container:" + imageOS() + "/" + runtime.GOARCH + ";isolation=" + isolation()}
}
func (imageDriver) Accepts(spec api.RunSpec) bool { return spec.Image != "" }

// imageOS is the OS whose image variants this machine runs: Android runs
// the Linux ones (statically linked programs work; glibc ones need its
// loader, which Android does not have).
func imageOS() string {
	if runtime.GOOS == "android" {
		return "linux"
	}
	return runtime.GOOS
}

func (imageDriver) Start(ctx context.Context, s *supervisor, spec api.RunSpec, restore []byte) (process, error) {
	if !execSupported || s.a.o.DisableExec {
		return nil, errors.New("processes are not available on this machine")
	}
	wasm := strings.HasSuffix(spec.Platform, ";wasm")
	plat := v1.Platform{OS: imageOS(), Architecture: runtime.GOARCH}
	if wasm {
		plat = v1.Platform{OS: "wasip1", Architecture: "wasm"}
	}
	rootfs, cfg, digest, err := pullImage(ctx, s.a.o.StateDir, spec.Image, plat, s.out)
	if err != nil {
		return nil, err
	}
	argv := imageArgv(cfg, spec)
	if len(argv) == 0 {
		return nil, errors.New("the image has no entrypoint or command")
	}

	// The volume: a directory the process sees as $UNC_STATE, carried in
	// the Run's checkpoint from machine to machine.
	volume := ""
	if spec.State != nil && spec.State.Adapter == api.AdapterVolume {
		volume = filepath.Join(s.a.o.StateDir, "runs", s.run.UID, "volume")
		_ = os.RemoveAll(volume)
		if err := os.MkdirAll(volume, 0o755); err != nil {
			return nil, err
		}
		if restore != nil {
			if err := unpackVolume(restore, volume); err != nil {
				return nil, fmt.Errorf("restore volume: %w", err)
			}
		}
	}

	iso := isolation()
	if wasm {
		iso = "wasm"
	}
	// A Run with files (a Pod's volumes) gets its own copy of the image's
	// filesystem, hard-linked from the shared one, with the files in it.
	runRoot := ""
	if len(spec.Files) > 0 && !wasm {
		runRoot = filepath.Join(s.a.o.StateDir, "runs", s.run.UID, "rootfs")
		if err := cloneTree(rootfs, runRoot); err != nil {
			_ = os.RemoveAll(runRoot)
			return nil, fmt.Errorf("copy the image's filesystem: %w", err)
		}
		if err := writeFiles(runRoot, spec.Files); err != nil {
			_ = os.RemoveAll(runRoot)
			return nil, err
		}
		rootfs = runRoot
	}
	// Inside a chroot or a wasm sandbox the rootfs is "/" and the volume is
	// mounted at /unc-state; as a plain process both are host paths.
	rootRef, stateRef := rootfs, volume
	if iso != "process" {
		rootRef, stateRef = "", "/unc-state"
		if volume == "" {
			stateRef = ""
		}
	}
	sub := func(v string) string {
		return strings.ReplaceAll(strings.ReplaceAll(v, "${UNC_ROOTFS}", rootRef), "${UNC_STATE}", stateRef)
	}
	for i := range argv {
		argv[i] = sub(argv[i])
	}
	var env []string
	if iso == "process" {
		for _, e := range os.Environ() {
			if !strings.HasPrefix(e, "fn#") {
				env = append(env, e)
			}
		}
	}
	for _, e := range cfg.Env {
		// As a plain process, the image's PATH points into its own
		// filesystem, not the host's.
		if iso == "process" && strings.HasPrefix(e, "PATH=") {
			continue
		}
		env = append(env, sub(e))
	}
	env = append(env, "UNC_ROOTFS="+rootRef, "UNC_MACHINE="+s.a.o.Name, "UNC_ISOLATION="+iso, "UNC_RUN="+spec.Program,
		"UNCONTAINED_MACHINE="+s.a.o.Name, "UNCONTAINED_OS="+s.a.info.OS)
	if stateRef != "" {
		env = append(env, "UNC_STATE="+stateRef)
	}
	for _, e := range spec.Env {
		env = append(env, e.Name+"="+sub(e.Value))
	}
	fmt.Fprintf(s.out, "image %s@%s, %s/%s, isolation=%s\n", spec.Image, digest[:19], plat.OS, plat.Architecture, iso)
	if wasm {
		return startImageWasm(ctx, s, rootfs, argv, env, volume)
	}

	wd := "/"
	if cfg.WorkingDir != "" {
		wd = cfg.WorkingDir
	}
	cleanup := func() {}
	var cmd *exec.Cmd
	var zp *zoneProc
	pi := podIsolation{Kind: iso, Rootfs: rootfs, Env: env, Dir: wd}
	switch iso {
	case "process":
		// A bare command name is looked up in the image's PATH inside the
		// rootfs (python:3.13-slim starts "python3"); the host's PATH only
		// when the image has no such program.
		bin, args := inRootfs(rootfs, lookInRootfs(rootfs, argv[0], cfg.Env)), argv[1:]
		if imageOS() == "linux" {
			bin, args = viaLoader(rootfs, bin, args)
		}
		cmd = exec.Command(bin, args...)
		cmd.Dir = inRootfs(rootfs, wd)
		pi.Dir = cmd.Dir
	case "zone":
		// The Pod's zone; the entrypoint runs there through zlogin.
		cmd = &exec.Cmd{Path: lookInRootfs(rootfs, argv[0], env), Args: argv, Env: env}
		if zp, err = enterZone(cmd, rootfs, volume, wd, s.run.UID, spec); err != nil {
			if runRoot != "" {
				_ = os.RemoveAll(runRoot)
			}
			return nil, err
		}
		cleanup = zp.cleanup
		fmt.Fprintf(s.out, "zone %s, address %s\n", zp.zone, zp.ip)
		// kubectl exec enters the same zone and filesystem.
		pi.Zone, pi.Run = zp.zone, s.run.UID
	default:
		// exec.Cmd with a path inside the new root: the kernel resolves
		// it after the chroot.
		cmd = &exec.Cmd{Path: lookInRootfs(rootfs, argv[0], env), Args: argv}
		// A name of the Run's own (a FreeBSD jail's, an illumos zone's),
		// for `kubectl exec` to find it by.
		pi.Jail = "unc-" + strings.ReplaceAll(s.run.UID, "-", "")
		if cleanup, err = enterRootfs(cmd, &pi, volume, wd, spec.Hostname); err != nil {
			if runRoot != "" {
				_ = os.RemoveAll(runRoot)
			}
			return nil, err
		}
	}
	if runRoot != "" {
		unmount := cleanup
		cleanup = func() { unmount(); _ = os.RemoveAll(runRoot) }
	}
	if cmd.Env == nil {
		cmd.Env = env
	}
	cmd.Stdout, cmd.Stderr = s.out, s.out
	if cmd.SysProcAttr == nil {
		setProcAttr(cmd)
	}
	if err := cmd.Start(); err != nil {
		cleanup()
		return nil, err
	}
	p := &imageProcess{execProcess: &execProcess{cmd: cmd, iso: pi}, volume: volume, cleanup: cleanup}
	if zp != nil {
		p.stop, p.sandbox, p.podIP = zp.stop, zp.zone, zp.ip
	}
	return p, nil
}

// imageArgv is the command line of an image's process: the entrypoint
// and Cmd of the image, with the Run's Command replacing the entrypoint
// and Cmd and its Args following them (or, with ReplaceCmd, replacing Cmd
// as the args of a Kubernetes container do).
func imageArgv(cfg v1.Config, spec api.RunSpec) []string {
	argv := append(append([]string{}, cfg.Entrypoint...), cfg.Cmd...)
	switch {
	case len(spec.Command) > 0:
		argv = append([]string{}, spec.Command...)
	case spec.ReplaceCmd && len(spec.Args) > 0:
		argv = append([]string{}, cfg.Entrypoint...)
	}
	return append(argv, spec.Args...)
}

// cloneTree copies a directory tree with hard links for regular files
// (a plain copy where links fail), so that files written into the copy
// later do not change the original.
func cloneTree(src, dst string) error {
	_ = os.RemoveAll(dst)
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		t := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.MkdirAll(t, info.Mode().Perm()|0o700)
		case info.Mode()&os.ModeSymlink != 0:
			l, err := os.Readlink(p)
			if err != nil {
				return err
			}
			if err := os.Symlink(l, t); err != nil && runtime.GOOS != "windows" {
				return err
			}
			return nil
		case info.Mode().IsRegular():
			// Never open an existing t for writing: it may be a link to
			// the shared image.
			_ = os.Remove(t)
			if os.Link(p, t) == nil {
				return nil
			}
			return copyFile(p, t, info.Mode().Perm())
		}
		return nil // devices, sockets: not in images
	})
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, mode|0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// writeFiles places a Run's files into its filesystem. A path that exists
// is removed first: it may be a hard link into the shared image.
func writeFiles(rootfs string, files []api.File) error {
	for _, f := range files {
		p := path.Clean("/" + f.Path)
		if p == "/" {
			continue
		}
		t := inRootfs(rootfs, p)
		if f.Dir {
			mode := os.FileMode(0o755)
			if f.Mode != 0 {
				mode = os.FileMode(f.Mode) & os.ModePerm
			}
			if err := os.MkdirAll(t, mode); err != nil {
				return fmt.Errorf("file %s: %w", p, err)
			}
			_ = os.Chmod(t, mode)
			continue
		}
		mode := os.FileMode(0o644)
		if f.Mode != 0 {
			mode = os.FileMode(f.Mode) & os.ModePerm
		}
		if err := os.MkdirAll(filepath.Dir(t), 0o755); err != nil {
			return fmt.Errorf("file %s: %w", p, err)
		}
		_ = os.Remove(t)
		if err := os.WriteFile(t, f.Data, mode); err != nil {
			return fmt.Errorf("file %s: %w", p, err)
		}
		_ = os.Chmod(t, mode)
	}
	return nil
}

// imageProcess is a process started from an image, with its volume and
// the mounts made for it.
type imageProcess struct {
	*execProcess
	volume  string
	cleanup func()
	done    sync.Once
	// stop ends the process inside its isolation where signalling the
	// started command does not reach it (zlogin).
	stop           func()
	sandbox, podIP string
}

func (p *imageProcess) Stop() {
	if p.stop != nil {
		p.stop()
	}
	p.execProcess.Stop()
}

// Sandbox names the isolated instance and its own address, if any.
func (p *imageProcess) Sandbox() (string, string) { return p.sandbox, p.podIP }

func (p *imageProcess) Wait() (int, error) {
	code, err := p.execProcess.Wait()
	p.done.Do(p.cleanup)
	return code, err
}

func (p *imageProcess) Checkpoint() ([]byte, error) {
	if p.volume == "" {
		return nil, nil
	}
	return packVolume(p.volume)
}

// lookInRootfs finds a command without a slash in the image's PATH, as
// a container runtime would; the result is a path inside the rootfs.
func lookInRootfs(rootfs, name string, env []string) string {
	if strings.Contains(name, "/") {
		return name
	}
	dirs := "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, "PATH="); ok {
			dirs = v
		}
	}
	for _, d := range filepath.SplitList(dirs) {
		p := path.Join(d, name)
		if fi, err := os.Stat(filepath.Join(rootfs, filepath.FromSlash(p))); err == nil && !fi.IsDir() {
			return p
		}
	}
	return name
}

// inRootfs maps an absolute path of the image to the unpacked rootfs.
func inRootfs(rootfs, p string) string {
	switch {
	case runtime.GOOS == "windows" && len(p) > 2 && (p[1] == ':'):
		return filepath.Join(rootfs, filepath.FromSlash(strings.ReplaceAll(p[2:], `\`, "/")))
	case strings.HasPrefix(p, "/"):
		return filepath.Join(rootfs, filepath.FromSlash(p))
	}
	return p
}

var pullMu sync.Mutex

// pullImage fetches the variant for this platform and unpacks it once per
// digest under <state>/images.
func pullImage(ctx context.Context, stateDir, ref string, plat v1.Platform, out io.Writer) (rootfs string, cfg v1.Config, digest string, err error) {
	pullMu.Lock()
	defer pullMu.Unlock()
	var opts []name.Option
	if r, perr := name.ParseReference(ref); perr == nil {
		for _, h := range InsecureRegistries {
			if r.Context().RegistryStr() == h {
				opts = append(opts, name.Insecure)
			}
		}
	}
	r, err := name.ParseReference(ref, opts...)
	if err != nil {
		return "", cfg, "", err
	}
	img, err := remote.Image(r, remote.WithContext(ctx), remote.WithAuthFromKeychain(registryKeychain{}), remote.WithPlatform(plat))
	if err != nil {
		return "", cfg, "", fmt.Errorf("pull %s for %s/%s: %w", ref, plat.OS, plat.Architecture, err)
	}
	d, err := img.Digest()
	if err != nil {
		return "", cfg, "", err
	}
	cf, err := img.ConfigFile()
	if err != nil {
		return "", cfg, "", err
	}
	if cf.OS != "" && (cf.OS != plat.OS || (cf.Architecture != "" && cf.Architecture != plat.Architecture)) {
		return "", cfg, "", fmt.Errorf("%s has no %s/%s variant (got %s/%s)", ref, plat.OS, plat.Architecture, cf.OS, cf.Architecture)
	}
	digest = d.String()
	dir := filepath.Join(stateDir, "images", strings.ReplaceAll(digest, ":", "-"))
	rootfs = filepath.Join(dir, "rootfs")
	if _, err := os.Stat(filepath.Join(dir, "complete")); err == nil {
		return rootfs, cf.Config, digest, nil
	}
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(rootfs, 0o755); err != nil {
		return "", cfg, "", err
	}
	layers, err := img.Layers()
	if err != nil {
		return "", cfg, "", err
	}
	// Windows variants carry the nanoserver base, which a native run does
	// not need; any other base is part of the program.
	skip := 0
	if cf.OS == "windows" {
		skip, _ = strconv.Atoi(cf.Config.Labels["dev.uncontained.base-layers"])
	}
	var size int64
	links := &deferredLinks{}
	for i, l := range layers {
		if i < skip {
			continue
		}
		n, err := unpackLayer(l, rootfs, links)
		if err != nil {
			return "", cfg, "", fmt.Errorf("layer %d: %w", i, err)
		}
		size += n
	}
	if err := links.copy(rootfs); err != nil {
		return "", cfg, "", err
	}
	fmt.Fprintf(out, "pulled %s: %d layers, %d KiB unpacked\n", digest[:19], len(layers)-skip, size>>10)
	return rootfs, cf.Config, digest, os.WriteFile(filepath.Join(dir, "complete"), nil, 0o644)
}

// unpackLayer extracts a layer, applying OCI whiteouts. Windows layers
// keep their files under Files/.
func unpackLayer(l v1.Layer, rootfs string, links *deferredLinks) (int64, error) {
	rc, err := l.Uncompressed()
	if err != nil {
		return 0, err
	}
	defer rc.Close()
	tr := tar.NewReader(rc)
	var total int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return total, nil
		}
		if err != nil {
			return total, err
		}
		p := path.Clean("/" + h.Name)
		windows := runtime.GOOS == "windows"
		if windows {
			rest, ok := strings.CutPrefix(p, "/Files")
			if !ok {
				continue // Hives/ and other metadata
			}
			p = path.Clean("/" + rest)
		}
		if p == "/" {
			continue
		}
		target := filepath.Join(rootfs, filepath.FromSlash(p))
		base := path.Base(p)
		if base == ".wh..wh..opq" {
			links.removeUnder(path.Dir(p))
			entries, _ := os.ReadDir(filepath.Dir(target))
			for _, e := range entries {
				_ = os.RemoveAll(filepath.Join(filepath.Dir(target), e.Name()))
			}
			continue
		}
		if strings.HasPrefix(base, ".wh.") {
			_ = os.RemoveAll(filepath.Join(filepath.Dir(target), strings.TrimPrefix(base, ".wh.")))
			links.remove(path.Join(path.Dir(p), strings.TrimPrefix(base, ".wh.")))
			continue
		}
		mode := os.FileMode(h.Mode & 0o777)
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, mode|0o700); err != nil {
				return total, err
			}
			_ = os.Chmod(target, mode|0o700)
		case tar.TypeReg:
			_ = os.MkdirAll(filepath.Dir(target), 0o755)
			_ = os.Remove(target)
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode|0o600)
			if err != nil {
				return total, err
			}
			n, err := io.Copy(f, tr)
			f.Close()
			if err != nil {
				return total, err
			}
			// the layer's mode, whatever the agent's umask
			_ = os.Chmod(target, mode)
			total += n
		case tar.TypeSymlink:
			_ = os.MkdirAll(filepath.Dir(target), 0o755)
			_ = os.RemoveAll(target)
			if !linksSupported {
				links.add(p, linkTarget(p, h.Linkname))
				continue
			}
			if err := os.Symlink(h.Linkname, target); err != nil && runtime.GOOS != "windows" {
				return total, err
			}
		case tar.TypeLink:
			ln := path.Clean("/" + h.Linkname)
			if windows {
				ln = path.Clean("/" + strings.TrimPrefix(ln, "/Files"))
			}
			_ = os.MkdirAll(filepath.Dir(target), 0o755)
			_ = os.RemoveAll(target)
			if !linksSupported {
				links.add(p, ln)
				continue
			}
			src := filepath.Join(rootfs, filepath.FromSlash(ln))
			if err := linkOrCopy(src, target); err != nil {
				return total, err
			}
		}
	}
}

// linkOrCopy makes a hard link, or a copy where the file system or the
// sandbox refuses hard links (Android's /data/local/tmp under SELinux).
func linkOrCopy(src, dst string) error {
	if err := os.Link(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, fi.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
