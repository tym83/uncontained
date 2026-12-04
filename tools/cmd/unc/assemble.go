package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/tym83/uncontained/tools/internal/ocibuild"
)

func cmdAssemble(args []string) error {
	fs := flag.NewFlagSet("image assemble", flag.ExitOnError)
	in := fs.String("in", "", "directory with one subdirectory (variant.json + layers) per platform")
	ref := fs.String("ref", "", "reference to push the index to")
	report := fs.String("report", "", "write the JSON report here")
	summary := fs.String("summary", "", "append a Markdown table here (e.g. $GITHUB_STEP_SUMMARY)")
	dry := fs.Bool("dry-run", false, "build and report, do not push")
	var ann multiFlag
	fs.Var(&ann, "annotation", "index annotation key=value (repeatable)")
	fs.Parse(args)
	if *in == "" || *ref == "" {
		return fmt.Errorf("--in and --ref are required")
	}
	vs, err := ocibuild.LoadVariants(*in)
	if err != nil {
		return err
	}
	rep, err := ocibuild.Assemble(*ref, vs, ann.kv(), !*dry)
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(rep, "", "  ")
	if *report != "" {
		if err := os.WriteFile(*report, b, 0o644); err != nil {
			return err
		}
	} else {
		fmt.Println(string(b))
	}
	if *summary != "" {
		f, err := os.OpenFile(*summary, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		fmt.Fprintln(f, rep.Markdown())
	}
	verb := "pushed"
	if *dry {
		verb = "built (dry run)"
	}
	fmt.Fprintf(os.Stderr, "%s %s@%s (%d variants)\n", verb, *ref, rep.Digest, len(rep.Variants))
	return nil
}

type multiFlag []string

func (m *multiFlag) String() string     { return fmt.Sprint(*m) }
func (m *multiFlag) Set(s string) error { *m = append(*m, s); return nil }
func (m multiFlag) kv() map[string]string {
	out := map[string]string{}
	for _, s := range m {
		for i := 0; i < len(s); i++ {
			if s[i] == '=' {
				out[s[:i]] = s[i+1:]
				break
			}
		}
	}
	return out
}
