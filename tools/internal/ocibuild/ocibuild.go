// Package ocibuild assembles multi-platform OCI images from per-platform
// directories: every variant is a list of layer directories plus an image
// config, and all variants go into one index whose platform entries may name
// any GOOS (darwin, windows, freebsd, illumos, plan9, wasip1).
//
// Layers are built deterministically (sorted entries, uid/gid 0, fixed
// mtime), so the same directory produces the same digest on every runner;
// that is what makes an application layer shared between variants.
package ocibuild

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// Variant describes one platform entry of the index. It is read from
// variant.json in the variant's directory; layer paths are relative to it.
type Variant struct {
	OS         string   `json:"os"`
	Arch       string   `json:"arch"`
	ArchVar    string   `json:"variant,omitempty"`
	OSVersion  string   `json:"osVersion,omitempty"`
	OSFeatures []string `json:"osFeatures,omitempty"`
	// Base is an optional base image (a Windows variant uses nanoserver so
	// that it also runs as a process-isolated Windows container).
	Base         string            `json:"base,omitempty"`
	Layers       []string          `json:"layers"`
	Entrypoint   []string          `json:"entrypoint,omitempty"`
	Cmd          []string          `json:"cmd,omitempty"`
	Env          []string          `json:"env,omitempty"`
	WorkingDir   string            `json:"workingDir,omitempty"`
	ExposedPorts []string          `json:"exposedPorts,omitempty"`
	Labels       map[string]string `json:"labels,omitempty"`
	Annotations  map[string]string `json:"annotations,omitempty"`
	// BuildSeconds is the time the per-platform build job spent producing
	// the layer directories; it is copied into the report.
	BuildSeconds float64 `json:"buildSeconds,omitempty"`

	dir string
}

// LayerReport describes one layer of a variant.
type LayerReport struct {
	Digest       string `json:"digest"`
	Size         int64  `json:"size"`
	Uncompressed int64  `json:"uncompressedSize"`
	FromBase     bool   `json:"fromBase,omitempty"`
	Source       string `json:"source,omitempty"`
}

// VariantReport is what Assemble learned about one variant.
type VariantReport struct {
	Platform     string        `json:"platform"`
	Digest       string        `json:"digest"`
	Layers       []LayerReport `json:"layers"`
	Size         int64         `json:"size"`
	OwnSize      int64         `json:"ownSize"`
	BuildSeconds float64       `json:"buildSeconds,omitempty"`
}

// Report is written next to the pushed index.
type Report struct {
	Ref          string          `json:"ref"`
	Digest       string          `json:"digest"`
	Variants     []VariantReport `json:"variants"`
	SharedLayers []string        `json:"sharedLayers"`
	TotalLayers  int             `json:"totalLayers"`
	PushSeconds  float64         `json:"pushSeconds"`
}

// LoadVariants reads every <dir>/*/variant.json.
func LoadVariants(dir string) ([]*Variant, error) {
	matches, err := filepath.Glob(filepath.Join(dir, "*", "variant.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(matches)
	var out []*Variant
	for _, m := range matches {
		b, err := os.ReadFile(m)
		if err != nil {
			return nil, err
		}
		v := &Variant{}
		if err := json.Unmarshal(b, v); err != nil {
			return nil, fmt.Errorf("%s: %w", m, err)
		}
		v.dir = filepath.Dir(m)
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no */variant.json under %s", dir)
	}
	return out, nil
}

// Platform returns os/arch[/variant].
func (v *Variant) Platform() string {
	p := v.OS + "/" + v.Arch
	if v.ArchVar != "" {
		p += "/" + v.ArchVar
	}
	return p
}

// epoch is the mtime of every entry, so layers are reproducible.
var epoch = time.Unix(0, 0).UTC()

// windowsSD makes files readable and executable in a Windows container
// (owner and group BUILTIN\Users), as go-containerregistry does.
const windowsSD = "AQAAgBQAAAAkAAAAAAAAAAAAAAABAgAAAAAABSAAAAAhAgAAAQIAAAAAAAUgAAAAIQIAAA=="

// TarDir writes dir as a reproducible tar. With windows set, entries go under
// Files/ with an empty Hives/ next to it, the layout Windows containers use.
func TarDir(dir string, windows bool) ([]byte, error) {
	var paths []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != dir {
			paths = append(paths, p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	buf := new(bytes.Buffer)
	tw := tar.NewWriter(buf)
	if windows {
		for _, d := range []string{"Files", "Hives"} {
			if err := tw.WriteHeader(&tar.Header{Name: d, Typeflag: tar.TypeDir, Mode: 0o555, ModTime: epoch, Format: tar.FormatPAX}); err != nil {
				return nil, err
			}
		}
	}
	type seen struct {
		name string
		fi   os.FileInfo
	}
	bySize := map[int64][]seen{} // hard links: the same file written once
	for _, p := range paths {
		fi, err := os.Lstat(p)
		if err != nil {
			return nil, err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		link := ""
		if fi.Mode()&os.ModeSymlink != 0 {
			if link, err = os.Readlink(p); err != nil {
				return nil, err
			}
		}
		h, err := tar.FileInfoHeader(fi, link)
		if err != nil {
			return nil, err
		}
		h.Name = rel
		if fi.IsDir() {
			h.Name += "/"
		}
		h.Uid, h.Gid, h.Uname, h.Gname = 0, 0, "", ""
		h.ModTime, h.AccessTime, h.ChangeTime = epoch, time.Time{}, time.Time{}
		h.Format = tar.FormatPAX
		if windows {
			h.Name = path.Join("Files", h.Name)
			if fi.IsDir() {
				h.Name += "/"
			}
			h.PAXRecords = map[string]string{"MSWINDOWS.rawsd": windowsSD}
		}
		if fi.Mode().IsRegular() {
			for _, o := range bySize[fi.Size()] {
				if os.SameFile(o.fi, fi) {
					h.Typeflag, h.Linkname, h.Size = tar.TypeLink, o.name, 0
					break
				}
			}
			if h.Typeflag != tar.TypeLink {
				bySize[fi.Size()] = append(bySize[fi.Size()], seen{h.Name, fi})
			}
		}
		if err := tw.WriteHeader(h); err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeReg {
			f, err := os.Open(p)
			if err != nil {
				return nil, err
			}
			_, err = io.Copy(tw, f)
			f.Close()
			if err != nil {
				return nil, err
			}
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Layer returns a gzip layer of the tar bytes with the given media type.
func Layer(tarBytes []byte, mt types.MediaType) (v1.Layer, error) {
	return tarball.LayerFromOpener(func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(tarBytes)), nil
	}, tarball.WithMediaType(mt), tarball.WithCompressedCaching)
}

// Image builds the image of one variant. layerSrc maps each layer's digest
// to its source directory, for the report.
func (v *Variant) Image(layerSrc map[v1.Hash]string, uncompressed map[v1.Hash]int64) (v1.Image, int, error) {
	windows := v.OS == "windows"
	var img v1.Image = empty.Image
	layerMT := types.OCILayer
	baseLayers := 0
	if v.Base != "" {
		ref, err := name.ParseReference(v.Base)
		if err != nil {
			return nil, 0, err
		}
		base, err := remote.Image(ref, remote.WithAuthFromKeychain(authn.DefaultKeychain),
			remote.WithPlatform(v1.Platform{OS: v.OS, Architecture: v.Arch}))
		if err != nil {
			return nil, 0, fmt.Errorf("base %s: %w", v.Base, err)
		}
		img = base
		ls, _ := base.Layers()
		baseLayers = len(ls)
		if mt, _ := base.MediaType(); mt == types.DockerManifestSchema2 {
			layerMT = types.DockerLayer
		}
	} else {
		img = mutate.MediaType(img, types.OCIManifestSchema1)
		img = mutate.ConfigMediaType(img, types.OCIConfigJSON)
	}
	for _, l := range v.Layers {
		src := filepath.Join(v.dir, l)
		tb, err := TarDir(src, windows)
		if err != nil {
			return nil, 0, fmt.Errorf("layer %s: %w", src, err)
		}
		layer, err := Layer(tb, layerMT)
		if err != nil {
			return nil, 0, err
		}
		d, err := layer.Digest()
		if err != nil {
			return nil, 0, err
		}
		layerSrc[d] = l
		uncompressed[d] = int64(len(tb))
		if img, err = mutate.AppendLayers(img, layer); err != nil {
			return nil, 0, err
		}
	}
	cf, err := img.ConfigFile()
	if err != nil {
		return nil, 0, err
	}
	cf = cf.DeepCopy()
	cf.OS, cf.Architecture, cf.Variant = v.OS, v.Arch, v.ArchVar
	if v.OSVersion != "" {
		cf.OSVersion = v.OSVersion
	}
	if len(v.OSFeatures) > 0 {
		cf.OSFeatures = v.OSFeatures
	}
	cf.Created = v1.Time{Time: epoch}
	c := &cf.Config
	if v.Entrypoint != nil {
		c.Entrypoint = v.Entrypoint
	}
	if v.Cmd != nil {
		c.Cmd = v.Cmd
	} else if v.Entrypoint != nil {
		c.Cmd = nil // a base image's Cmd (nanoserver: cmd.exe) is not an argument of our entrypoint
	}
	c.Env = append(c.Env, v.Env...)
	if v.WorkingDir != "" {
		c.WorkingDir = v.WorkingDir
	}
	if len(v.ExposedPorts) > 0 {
		c.ExposedPorts = map[string]struct{}{}
		for _, p := range v.ExposedPorts {
			c.ExposedPorts[p] = struct{}{}
		}
	}
	if c.Labels == nil {
		c.Labels = map[string]string{}
	}
	for k, val := range v.Labels {
		c.Labels[k] = val
	}
	// only a Windows base (nanoserver) is there for container runtimes
	// alone; a Linux base such as python:3.13-slim is the program's own
	if baseLayers > 0 && v.OS == "windows" {
		c.Labels["dev.uncontained.base-layers"] = fmt.Sprint(baseLayers)
	}
	img, err = mutate.ConfigFile(img, cf)
	return img, baseLayers, err
}

// Assemble builds every variant, pushes them and the index to ref and
// returns a report. With push false it only builds and reports.
func Assemble(ref string, variants []*Variant, annotations map[string]string, push bool) (*Report, error) {
	var idx v1.ImageIndex = mutate.IndexMediaType(empty.Index, types.OCIImageIndex)
	if len(annotations) > 0 {
		idx = mutate.Annotations(idx, annotations).(v1.ImageIndex)
	}
	rep := &Report{Ref: ref}
	layerSrc := map[v1.Hash]string{}
	uncompressed := map[v1.Hash]int64{}
	seen := map[string]int{}
	for _, v := range variants {
		img, baseLayers, err := v.Image(layerSrc, uncompressed)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", v.Platform(), err)
		}
		cf, err := img.ConfigFile()
		if err != nil {
			return nil, err
		}
		d, err := img.Digest()
		if err != nil {
			return nil, err
		}
		vr := VariantReport{Platform: v.Platform(), Digest: d.String(), BuildSeconds: v.BuildSeconds}
		ls, err := img.Layers()
		if err != nil {
			return nil, err
		}
		for i, l := range ls {
			ld, _ := l.Digest()
			sz, _ := l.Size()
			lr := LayerReport{Digest: ld.String(), Size: sz, FromBase: i < baseLayers, Source: layerSrc[ld], Uncompressed: uncompressed[ld]}
			vr.Layers = append(vr.Layers, lr)
			vr.Size += sz
			if !lr.FromBase {
				vr.OwnSize += sz
			}
			seen[ld.String()]++
		}
		rep.Variants = append(rep.Variants, vr)
		desc := v1.Descriptor{
			Platform: &v1.Platform{
				OS: cf.OS, Architecture: cf.Architecture, Variant: cf.Variant,
				OSVersion: cf.OSVersion, OSFeatures: cf.OSFeatures,
			},
			Annotations: v.Annotations,
		}
		idx = mutate.AppendManifests(idx, mutate.IndexAddendum{Add: img, Descriptor: desc})
	}
	for d, n := range seen {
		if n > 1 {
			rep.SharedLayers = append(rep.SharedLayers, d)
		}
	}
	sort.Strings(rep.SharedLayers)
	rep.TotalLayers = len(seen)
	d, err := idx.Digest()
	if err != nil {
		return nil, err
	}
	rep.Digest = d.String()
	if !push {
		return rep, nil
	}
	r, err := name.ParseReference(ref)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	if err := remote.WriteIndex(r, idx, remote.WithAuthFromKeychain(authn.DefaultKeychain)); err != nil {
		return nil, fmt.Errorf("push %s: %w", ref, err)
	}
	rep.PushSeconds = time.Since(start).Seconds()
	return rep, nil
}

// Markdown renders the report as a table for job summaries and docs.
func (r *Report) Markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "### %s\n\nIndex digest `%s`; %d distinct layers, %d shared between variants; push %.1f s.\n\n",
		r.Ref, r.Digest, r.TotalLayers, len(r.SharedLayers), r.PushSeconds)
	b.WriteString("| Platform | Build, s | Layers (own) | Compressed own size | Total with base | Manifest |\n|---|---:|---:|---:|---:|---|\n")
	for _, v := range r.Variants {
		own := 0
		for _, l := range v.Layers {
			if !l.FromBase {
				own++
			}
		}
		fmt.Fprintf(&b, "| %s | %.0f | %d (%d) | %s | %s | `%s` |\n", v.Platform, v.BuildSeconds, len(v.Layers), own,
			human(v.OwnSize), human(v.Size), v.Digest[:19])
	}
	return b.String()
}

func human(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
