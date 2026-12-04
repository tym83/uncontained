package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/tym83/uncontained/tools/internal/convert"
	"github.com/tym83/uncontained/tools/internal/ocibuild"
)

func cmdConvert(args []string) error {
	if len(args) > 0 && args[0] == "classify" {
		return cmdClassify(args[1:])
	}
	fs := flag.NewFlagSet("convert", flag.ExitOnError)
	to := fs.String("to", strings.Join(convert.Targets, ","), "target platforms")
	work := fs.String("work", "", "working directory (default: a temp dir)")
	blink := fs.String("blink-dir", "", "directory with blink-<os>-<arch>[.exe] for the emulate method")
	push := fs.String("push", "", "assemble the variants and push the index here")
	report := fs.String("report", "", "write the JSON report here")
	summary := fs.String("summary", "", "append a Markdown table here")
	method := fs.String("method", "", "force this method (rebuild, interpreter, emulate) for every target")
	// flags may follow the image
	var image string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		image, args = args[0], args[1:]
	}
	fs.Parse(args)
	if image == "" {
		image = fs.Arg(0)
	}
	if image == "" {
		return fmt.Errorf("usage: unc convert IMAGE [--to PLATFORMS] [--push REF]")
	}
	a, img, err := convert.Classify(image)
	if err != nil {
		return err
	}
	if *method != "" {
		for _, t := range strings.Split(*to, ",") {
			a.Methods[t] = convert.Method(*method)
		}
	}
	if *work == "" {
		if *work, err = os.MkdirTemp("", "unc-convert-"); err != nil {
			return err
		}
	}
	if *work, err = filepath.Abs(*work); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "unc: %s is %s (%s %s)\n", image, a.Class, a.Program, strings.Join(a.Args, " "))
	res, err := convert.Convert(a, img, strings.Split(*to, ","), convert.Options{Work: *work, BlinkDir: *blink})
	if err != nil {
		return err
	}
	out := map[string]any{"analysis": a, "results": res}
	if *push != "" {
		vs, err := ocibuild.LoadVariants(filepath.Join(*work, "variants"))
		if err != nil {
			return err
		}
		rep, err := ocibuild.Assemble(*push, vs, map[string]string{
			"org.opencontainers.image.source": "https://github.com/tym83/uncontained",
			"dev.uncontained.converted-from":  image,
		}, true)
		if err != nil {
			return err
		}
		out["index"] = rep
		fmt.Fprintf(os.Stderr, "unc: pushed %s@%s\n", *push, rep.Digest)
	}
	b, _ := json.MarshalIndent(out, "", "  ")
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
		fmt.Fprintf(f, "### %s (%s)\n\n| platform | method | ok | seconds | runtime | error |\n|---|---|---|---|---|---|\n", image, a.Class)
		for _, r := range res {
			fmt.Fprintf(f, "| %s | %s | %v | %.1f | %s | %s |\n", r.Platform, r.Method, r.OK, r.Seconds, r.Runtime, oneLine(r.Error, 200))
		}
		fmt.Fprintln(f)
	}
	for _, r := range res {
		if !r.OK {
			fmt.Fprintf(os.Stderr, "unc: %s %s: %s\n", r.Platform, r.Method, oneLine(r.Error, 400))
		}
	}
	return nil
}

// cmdClassify classifies images (arguments, or lines of --list) and writes
// JSON lines plus an optional Markdown table.
func cmdClassify(args []string) error {
	fs := flag.NewFlagSet("convert classify", flag.ExitOnError)
	list := fs.String("list", "", "file with one image per line (# comments; `<rank> <image>` is fine)")
	jsonOut := fs.String("json", "", "write JSON lines here (default stdout)")
	md := fs.String("md", "", "write a Markdown table here")
	fs.Parse(args)
	images := fs.Args()
	if *list != "" {
		f, err := os.Open(*list)
		if err != nil {
			return err
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			fl := strings.Fields(line)
			images = append(images, fl[len(fl)-1])
		}
		f.Close()
	}
	w := os.Stdout
	if *jsonOut != "" {
		f, err := os.Create(*jsonOut)
		if err != nil {
			return err
		}
		defer f.Close()
		w = f
	}
	var rows []*convert.Analysis
	for _, im := range images {
		a, _, err := convert.Classify(im)
		if err != nil {
			a = &convert.Analysis{Ref: im, Class: convert.ClassUnknown, Notes: []string{err.Error()}, Methods: map[string]convert.Method{}}
		}
		b, _ := json.Marshal(a)
		fmt.Fprintln(w, string(b))
		fmt.Fprintf(os.Stderr, "%-28s %-8s %s\n", im, a.Class, a.Program)
		rows = append(rows, a)
	}
	if *md != "" {
		var sb strings.Builder
		sb.WriteString("| image | class | program | " + strings.Join(convert.Targets, " | ") + " | notes |\n|---|---|---|")
		sb.WriteString(strings.Repeat("---|", len(convert.Targets)+1) + "\n")
		for _, a := range rows {
			prog := a.Program
			if a.Go != nil {
				prog += " (" + a.Go.Install + ")"
			} else if a.Version != "" {
				prog += " " + a.Version
			}
			fmt.Fprintf(&sb, "| %s | %s | `%s` |", a.Ref, a.Class, prog)
			for _, t := range convert.Targets {
				fmt.Fprintf(&sb, " %s |", a.Methods[t])
			}
			fmt.Fprintf(&sb, " %s |\n", oneLine(strings.Join(a.Notes, "; "), 200))
		}
		if err := os.WriteFile(*md, []byte(sb.String()), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func oneLine(s string, n int) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\n", " "), "|", "/")
	if len(s) > n {
		s = s[:n] + "..."
	}
	return s
}
