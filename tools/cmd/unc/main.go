// unc is the image side of uncontained: it assembles multi-OS OCI indexes
// and converts Linux images into native variants for other operating
// systems.
//
//	unc image assemble --in out/ --ref ghcr.io/tym83/unc-hello:v1 [--report r.json]
//	unc convert <image> [--to darwin/arm64,windows/amd64] [--out dir] [--push ref]
//	unc convert classify <image>...
package main

import (
	"fmt"
	"os"
)

func usage() {
	fmt.Fprint(os.Stderr, `usage:
  unc image assemble --in DIR --ref REF [--report FILE] [--summary FILE] [--dry-run]
  unc image run [--platform P] [--timeout D] REF [-- ARGS]
  unc convert IMAGE [--to PLATFORMS] [--work DIR] [--push REF] [--report FILE]
  unc convert classify [--json FILE] IMAGE...
  unc probe http URL [--expect TEXT] [--timeout 60s]
  unc probe redis HOST:PORT [--timeout 60s]
`)
	os.Exit(2)
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "image":
		if len(os.Args) < 3 {
			usage()
		}
		switch os.Args[2] {
		case "assemble":
			err = cmdAssemble(os.Args[3:])
		case "run":
			err = cmdRun(os.Args[3:])
		default:
			usage()
		}
	case "convert":
		err = cmdConvert(os.Args[2:])
	case "probe":
		err = cmdProbe(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "unc:", err)
		os.Exit(1)
	}
}
