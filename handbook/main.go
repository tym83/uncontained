// Command handbook builds the handbook: static pages made from the Markdown
// files of the repository, so that the text exists once.
//
//	go run . -out <directory>
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
)

func main() {
	root := flag.String("root", "..", "the root of the repository")
	out := flag.String("out", "", "the directory for the pages")
	flag.Parse()
	log.SetFlags(0)
	log.SetPrefix("handbook: ")
	if *out == "" {
		log.Fatal("name a directory with -out")
	}
	pages, err := Build(*root)
	if err == nil {
		err = write(*out, pages)
	}
	if err != nil {
		log.Fatal(err)
	}
	_, _ = fmt.Fprintf(os.Stdout, "handbook: %d files in %s\n", len(pages), *out)
}

func write(dir string, pages map[string][]byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // a public site
		return fmt.Errorf("cannot make the directory: %w", err)
	}
	for name, page := range pages {
		if err := os.WriteFile(filepath.Join(dir, name), page, 0o644); err != nil { //nolint:gosec // a public site
			return fmt.Errorf("cannot write a page: %w", err)
		}
	}
	return nil
}
