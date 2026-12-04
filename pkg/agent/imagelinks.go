//go:build !js

package agent

import (
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

// linksSupported is false on Plan 9, which has neither symbolic nor hard
// links. There a link in an image becomes a copy of what it points to:
// the alternative, a bind in a namespace file applied when the entrypoint
// starts, would make the rootfs depend on the agent's namespace setup and
// break tools that read the rootfs from outside. Copies cost space but
// behave the same for every reader.
var linksSupported = runtime.GOOS != "plan9"

// linkTarget resolves a symbolic link's target to an absolute path in the
// image.
func linkTarget(p, link string) string {
	if strings.HasPrefix(link, "/") {
		return path.Clean(link)
	}
	return path.Clean(path.Join(path.Dir(p), link))
}

// deferredLinks are links (image path -> image path of the target) to be
// copied once every layer is unpacked, since a target may come later.
type deferredLinks struct {
	order []string
	to    map[string]string
}

func (d *deferredLinks) add(p, target string) {
	if d.to == nil {
		d.to = map[string]string{}
	}
	if _, ok := d.to[p]; !ok {
		d.order = append(d.order, p)
	}
	d.to[p] = target
}

// removeUnder drops pending links inside directory p (an opaque whiteout).
func (d *deferredLinks) removeUnder(p string) {
	for q := range d.to {
		if strings.HasPrefix(q, strings.TrimSuffix(p, "/")+"/") {
			delete(d.to, q)
		}
	}
}

func (d *deferredLinks) remove(p string) {
	for q := range d.to {
		if q == p || strings.HasPrefix(q, p+"/") {
			delete(d.to, q)
		}
	}
}

// copy materializes the links. A link to another link is resolved through
// it; a link whose target is missing or that loops is skipped, as a
// dangling symbolic link would be.
func (d *deferredLinks) copy(rootfs string) error {
	host := func(p string) string { return filepath.Join(rootfs, filepath.FromSlash(p)) }
	for _, p := range d.order {
		t, ok := d.to[p]
		if !ok {
			continue
		}
		for i := 0; i < 40; i++ {
			next, isLink := d.to[t]
			if !isLink {
				break
			}
			t = next
		}
		if _, err := os.Stat(host(t)); err != nil {
			continue
		}
		if err := copyTree(host(t), host(p)); err != nil {
			return fmt.Errorf("link %s -> %s: %w", p, t, err)
		}
	}
	return nil
}

func copyTree(src, dst string) error {
	fi, err := os.Stat(src)
	if err != nil {
		return err
	}
	if fi.IsDir() {
		if err := os.MkdirAll(dst, fi.Mode().Perm()|0o700); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := copyTree(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fi.Mode().Perm()|0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
