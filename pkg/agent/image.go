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
// for this machine's own OS and architecture as a plain process: it pulls
// the variant, unpacks its layers into a directory and starts the
// entrypoint there. There is no isolation beyond a process group, so it
// reports "container:<os>/<arch>;isolation=process". Images follow the
// rules in docs/interfaces.md ("Multi-OS images").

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
	return []string{"container:" + runtime.GOOS + "/" + runtime.GOARCH + ";isolation=process"}
}
func (imageDriver) Accepts(spec api.RunSpec) bool { return spec.Image != "" }
func (imageDriver) Start(ctx context.Context, s *supervisor, spec api.RunSpec, restore []byte) (process, error) {
	if !execSupported || s.a.o.DisableExec {
		return nil, errors.New("processes are not available on this machine")
	}
	rootfs, cfg, digest, err := pullImage(ctx, s.a.o.StateDir, spec.Image, s.out)
	if err != nil {
		return nil, err
	}
	argv := append(append([]string{}, cfg.Entrypoint...), cfg.Cmd...)
	if len(spec.Command) > 0 {
		argv = append([]string{}, spec.Command...)
	}
	argv = append(argv, spec.Args...)
	if len(argv) == 0 {
		return nil, errors.New("the image has no entrypoint or command")
	}
	sub := func(v string) string { return strings.ReplaceAll(v, "${UNC_ROOTFS}", rootfs) }
	for i := range argv {
		argv[i] = sub(argv[i])
	}
	argv[0] = inRootfs(rootfs, argv[0])
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = rootfs
	if wd := cfg.WorkingDir; wd != "" && wd != "/" {
		cmd.Dir = inRootfs(rootfs, wd)
	}
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "fn#") {
			cmd.Env = append(cmd.Env, e)
		}
	}
	for _, e := range cfg.Env {
		// The image's PATH points into its own filesystem, not the host's.
		if strings.HasPrefix(e, "PATH=") {
			continue
		}
		cmd.Env = append(cmd.Env, sub(e))
	}
	cmd.Env = append(cmd.Env, "UNC_ROOTFS="+rootfs, "UNC_MACHINE="+s.a.o.Name, "UNC_ISOLATION=process", "UNC_RUN="+spec.Program,
		"UNCONTAINED_MACHINE="+s.a.o.Name, "UNCONTAINED_OS="+s.a.info.OS)
	for _, e := range spec.Env {
		cmd.Env = append(cmd.Env, e.Name+"="+sub(e.Value))
	}
	cmd.Stdout, cmd.Stderr = s.out, s.out
	setProcAttr(cmd)
	fmt.Fprintf(s.out, "image %s@%s, %s/%s, isolation=process\n", spec.Image, digest[:19], runtime.GOOS, runtime.GOARCH)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &execProcess{cmd: cmd}, nil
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
func pullImage(ctx context.Context, stateDir, ref string, out io.Writer) (rootfs string, cfg v1.Config, digest string, err error) {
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
	plat := v1.Platform{OS: runtime.GOOS, Architecture: runtime.GOARCH}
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
	skip, _ := strconv.Atoi(cf.Config.Labels["dev.uncontained.base-layers"])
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
		if runtime.GOOS == "windows" {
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
			_ = os.MkdirAll(filepath.Dir(target), 0o755)
			_ = os.RemoveAll(target)
			if !linksSupported {
				links.add(p, path.Clean("/"+h.Linkname))
				continue
			}
			src := filepath.Join(rootfs, filepath.FromSlash(path.Clean("/"+h.Linkname)))
			if err := os.Link(src, target); err != nil {
				return total, err
			}
		}
	}
}
