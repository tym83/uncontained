// mkindex builds a multi-platform OCI index from per-OS builds of the
// primes example and pushes it, for the image demo (hack/demo/r6-01-image.sh).
// usage: mkindex <ref> <dir with primes-<os>-<arch>> <os/arch>...
package main

import (
	"archive/tar"
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"io"
)

func main() {
	ref, err := name.ParseReference(os.Args[1], name.Insecure)
	if err != nil {
		log.Fatal(err)
	}
	var idx v1.ImageIndex = mutate.IndexMediaType(empty.Index, types.OCIImageIndex)
	for _, p := range os.Args[3:] {
		osn, arch, _ := strings.Cut(p, "/")
		bin, err := os.ReadFile(filepath.Join(os.Args[2], "primes-"+osn+"-"+arch))
		if err != nil {
			log.Fatal(err)
		}
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		tw.WriteHeader(&tar.Header{Name: "bin/", Typeflag: tar.TypeDir, Mode: 0o755})
		tw.WriteHeader(&tar.Header{Name: "bin/primes", Mode: 0o755, Size: int64(len(bin))})
		tw.Write(bin)
		tw.Close()
		b := buf.Bytes()
		layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil })
		if err != nil {
			log.Fatal(err)
		}
		img, err := mutate.AppendLayers(mutate.MediaType(empty.Image, types.OCIManifestSchema1), layer)
		if err != nil {
			log.Fatal(err)
		}
		cf, _ := img.ConfigFile()
		cf.OS, cf.Architecture = osn, arch
		cf.Config.Entrypoint = []string{"/bin/primes"}
		cf.Config.Env = []string{"PATH=/bin", "PRIMES_STEPS=3"}
		img, err = mutate.ConfigFile(img, cf)
		if err != nil {
			log.Fatal(err)
		}
		idx = mutate.AppendManifests(idx, mutate.IndexAddendum{Add: img, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: osn, Architecture: arch}}})
	}
	if err := remote.WriteIndex(ref, idx); err != nil {
		log.Fatal(err)
	}
	d, _ := idx.Digest()
	log.Printf("pushed %s@%s", ref, d)
}
