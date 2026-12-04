// Package ocirun pulls the variant of a multi-OS image for a platform,
// unpacks it into a directory and starts its entrypoint as a native process.
// It is the minimal runtime the uncontained images are tested with in CI;
// the agent's drivers add the OS sandbox around the same steps.
package ocirun

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// HostPlatform is GOOS/GOARCH of this process.
// HostPlatform is the variant this host runs natively; Android runs the
// Linux variants (statically linked programs work there, glibc ones do not).
func HostPlatform() v1.Platform {
	if runtime.GOOS == "android" {
		return v1.Platform{OS: "linux", Architecture: runtime.GOARCH}
	}
	return v1.Platform{OS: runtime.GOOS, Architecture: runtime.GOARCH}
}

// ParsePlatform parses os/arch[/variant].
func ParsePlatform(s string) (v1.Platform, error) {
	p, err := v1.ParsePlatform(s)
	if err != nil {
		return v1.Platform{}, err
	}
	return *p, nil
}

// Pull fetches the image for the platform.
func Pull(ref string, p v1.Platform) (v1.Image, error) {
	r, err := name.ParseReference(ref)
	if err != nil {
		return nil, err
	}
	return remote.Image(r, remote.WithAuthFromKeychain(authn.DefaultKeychain), remote.WithPlatform(p))
}

// Unpack extracts the layers of img into dir, applying whiteouts. Layers of
// a Windows base image (label dev.uncontained.base-layers) are skipped, and
// the Files/ prefix of Windows layers is removed.
func Unpack(img v1.Image, dir string) error {
	cf, err := img.ConfigFile()
	if err != nil {
		return err
	}
	skip := 0
	if s := cf.Config.Labels["dev.uncontained.base-layers"]; s != "" && cf.OS == "windows" {
		skip, _ = strconv.Atoi(s)
	}
	layers, err := img.Layers()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var links []link
	for i, l := range layers {
		if i < skip {
			continue
		}
		rc, err := l.Uncompressed()
		if err != nil {
			return err
		}
		err = extract(tar.NewReader(rc), dir, cf.OS == "windows", &links)
		rc.Close()
		if err != nil {
			return fmt.Errorf("layer %d: %w", i, err)
		}
	}
	// Symbolic links are made last: Windows needs to know whether the
	// target is a directory, so the target has to exist first.
	for _, ln := range links {
		if err := os.Remove(ln.path); err != nil && !os.IsNotExist(err) {
			continue // a non-empty directory a later layer put there wins
		}
		target := ln.target
		if runtime.GOOS == "windows" {
			target = filepath.FromSlash(target)
		}
		if err := os.Symlink(target, ln.path); err != nil && runtime.GOOS != "windows" {
			return err
		}
	}
	return nil
}

type link struct{ path, target string }

// ForEachEntry calls fn for every entry of every layer (no extraction).
func ForEachEntry(img v1.Image, fn func(layer int, h *tar.Header, r io.Reader) error) error {
	layers, err := img.Layers()
	if err != nil {
		return err
	}
	for i, l := range layers {
		rc, err := l.Uncompressed()
		if err != nil {
			return err
		}
		tr := tar.NewReader(rc)
		for {
			h, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				rc.Close()
				return fmt.Errorf("layer %d: %w", i, err)
			}
			if err := fn(i, h, tr); err != nil {
				rc.Close()
				return err
			}
		}
		rc.Close()
	}
	return nil
}

func extract(tr *tar.Reader, dir string, windows bool, links *[]link) error {
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := path.Clean("/" + h.Name)[1:]
		if windows {
			if name == "Files" || name == "Hives" || strings.HasPrefix(name, "Hives/") {
				continue
			}
			name = strings.TrimPrefix(name, "Files/")
		}
		if name == "" || name == "." {
			continue
		}
		target := filepath.Join(dir, filepath.FromSlash(name))
		base := path.Base(name)
		if base == ".wh..wh..opq" {
			d := filepath.Dir(target)
			ents, _ := os.ReadDir(d)
			for _, e := range ents {
				os.RemoveAll(filepath.Join(d, e.Name()))
			}
			continue
		}
		if strings.HasPrefix(base, ".wh.") {
			os.RemoveAll(filepath.Join(filepath.Dir(target), strings.TrimPrefix(base, ".wh.")))
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			os.RemoveAll(target)
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(h.Mode)&0o777|0o200)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, tr)
			f.Close()
			if err != nil {
				return err
			}
		case tar.TypeSymlink:
			os.RemoveAll(target)
			*links = append(*links, link{target, h.Linkname})
		case tar.TypeLink:
			os.RemoveAll(target)
			src := filepath.Join(dir, filepath.FromSlash(path.Clean("/" + h.Linkname)[1:]))
			if windows {
				src = filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(path.Clean("/" + h.Linkname)[1:], "Files/")))
			}
			if err := linkOrCopy(src, target); err != nil {
				return err
			}
		}
	}
}

// HostPath maps an absolute path inside the image (/usr/bin/x or
// C:\app\x.exe) to the unpacked rootfs.
func HostPath(rootfs, p string) string {
	p = strings.ReplaceAll(p, `\`, "/")
	if len(p) >= 2 && p[1] == ':' {
		p = p[2:]
	}
	if !strings.HasPrefix(p, "/") {
		return p
	}
	return filepath.Join(rootfs, filepath.FromSlash(p))
}

// Command returns argv (entrypoint + cmd, or args instead of cmd) and env
// for running the image from rootfs as a native process. Absolute paths in
// argv[0] are mapped into rootfs, and ${UNC_ROOTFS} in env and args is
// expanded, so relocatable runtimes find their files.
func Command(cf *v1.ConfigFile, rootfs string, args []string) (argv, env []string, err error) {
	// Arguments are appended to the entrypoint and command, as the agent
	// does: the same arguments then work for an original Linux image
	// (whose program is often its Cmd) and for its converted variants
	// (whose program is the Entrypoint).
	argv = append(append(append([]string{}, cf.Config.Entrypoint...), cf.Config.Cmd...), args...)
	if len(argv) == 0 {
		return nil, nil, errors.New("image has no entrypoint or cmd")
	}
	expand := func(s string) string { return strings.ReplaceAll(s, "${UNC_ROOTFS}", rootfs) }
	for i := range argv {
		argv[i] = expand(argv[i])
	}
	argv[0] = HostPath(rootfs, argv[0])
	for _, e := range cf.Config.Env {
		env = append(env, expand(e))
	}
	env = append(env, "UNC_ROOTFS="+rootfs)
	return argv, env, nil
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
