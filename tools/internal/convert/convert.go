package convert

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/tym83/uncontained/tools/internal/ocibuild"
	"github.com/tym83/uncontained/tools/internal/ocirun"
)

// Options control Convert.
type Options struct {
	Work     string // working directory; variants go to Work/variants/<os>-<arch>
	BlinkDir string // prebuilt blink binaries: blink-<os>-<arch>[.exe]
	// AppLimit caps the size of the application files copied from the
	// Linux image (WorkingDir tree and files named in the arguments).
	AppLimit int64
}

// Result is what happened for one target.
type Result struct {
	Platform string  `json:"platform"`
	Method   Method  `json:"method"`
	OK       bool    `json:"ok"`
	Seconds  float64 `json:"seconds"`
	Size     int64   `json:"size,omitempty"`
	Runtime  string  `json:"runtime,omitempty"`
	Error    string  `json:"error,omitempty"`
}

// Convert makes one variant directory per target (plus linux/amd64, which
// keeps the original image as its base) ready for ocibuild.Assemble.
func Convert(a *Analysis, img v1.Image, targets []string, o Options) ([]Result, error) {
	if o.AppLimit == 0 {
		o.AppLimit = 512 << 20
	}
	rootfs := filepath.Join(o.Work, "linux-rootfs")
	needRootfs := false
	for _, t := range targets {
		if a.Methods[t] != MethodNone && a.Methods[t] != "" {
			needRootfs = true
		}
	}
	if needRootfs {
		os.RemoveAll(rootfs)
		if err := ocirun.Unpack(img, rootfs); err != nil {
			return nil, fmt.Errorf("unpack: %w", err)
		}
	}
	if err := a.writeLinux(filepath.Join(o.Work, "variants", "linux-amd64")); err != nil {
		return nil, err
	}
	var res []Result
	for _, t := range targets {
		m := a.Methods[t]
		if m == "" {
			m = MethodNone
		}
		r := Result{Platform: t, Method: m}
		out := filepath.Join(o.Work, "variants", strings.ReplaceAll(t, "/", "-"))
		os.RemoveAll(out)
		t0 := time.Now()
		var err error
		switch m {
		case MethodRebuild:
			err = a.rebuild(t, rootfs, out, o)
		case MethodSwap:
			r.Runtime, err = a.swap(t, rootfs, out, o)
		case MethodEmulate:
			err = a.emulate(t, rootfs, out, o)
		default:
			err = fmt.Errorf("no method for %s on %s", a.Class, t)
		}
		r.Seconds = time.Since(t0).Seconds()
		if err != nil {
			r.Error = err.Error()
			os.RemoveAll(out)
		} else {
			r.OK = true
			r.Size = dirSize(out)
		}
		res = append(res, r)
	}
	return res, nil
}

func (a *Analysis) labels(rt string) map[string]string {
	return map[string]string{
		"org.opencontainers.image.source": "https://github.com/tym83/uncontained",
		"dev.uncontained.runtime":         rt,
		"dev.uncontained.converted-from":  a.Ref,
		"dev.uncontained.class":           string(a.Class),
	}
}

func (a *Analysis) writeLinux(out string) error {
	v := ocibuild.Variant{OS: "linux", Arch: "amd64", Base: a.Ref, Layers: []string{}, Labels: map[string]string{"org.opencontainers.image.source": "https://github.com/tym83/uncontained"}}
	return writeVariant(out, &v)
}

func writeVariant(out string, v *ocibuild.Variant) error {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(v, "", "  ")
	return os.WriteFile(filepath.Join(out, "variant.json"), b, 0o644)
}

func split(t string) (string, string) { o, a, _ := strings.Cut(t, "/"); return o, a }

// env returns the image env without PATH and the interpreter version
// variables of the Linux build.
func (a *Analysis) env(extraPath string) []string {
	var env []string
	for _, kv := range a.Env {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "PATH", "LD_LIBRARY_PATH", "GPG_KEY", "PYTHON_SHA256":
			continue
		}
		env = append(env, kv)
	}
	if extraPath != "" {
		env = append(env, "PATH="+extraPath)
	}
	return env
}

// rebuild compiles the Go program from the module and version recorded in
// its build info, with the same tags and ldflags, for the target.
func (a *Analysis) rebuild(t, rootfs, out string, o Options) error {
	g := a.Go
	goos, goarch := split(t)
	gopath, err := os.MkdirTemp(o.Work, "gopath-")
	if err != nil {
		return err
	}
	modcache := filepath.Join(gopath, "pkg", "mod")
	defer os.RemoveAll(gopath)
	defer func() { // module cache files are read-only: let go remove them
		c := exec.Command("go", "clean", "-modcache")
		c.Env = append(os.Environ(), "GOMODCACHE="+modcache)
		c.Run()
	}()
	args := []string{"install", "-trimpath"}
	if v := g.Settings["-tags"]; v != "" {
		args = append(args, "-tags="+v)
	}
	if v := g.Settings["-ldflags"]; v != "" {
		args = append(args, "-ldflags="+v)
	}
	args = append(args, g.Install)
	cmd := exec.Command("go", args...)
	cmd.Env = append(os.Environ(), "GOPATH="+gopath, "GOBIN=", "GOOS="+goos, "GOARCH="+goarch,
		"CGO_ENABLED=0", "GOTOOLCHAIN=auto", "GOMODCACHE="+modcache)
	b, err := cmd.CombinedOutput()
	if err != nil && strings.Contains(string(b), "replace directives") && g.InstallModule != "" {
		// go install refuses modules with replace directives; build in a copy
		// of the module's source instead, where they apply
		b, err = buildFromSource(g, goos, goarch, gopath, modcache, cmd.Env)
	}
	if err != nil {
		return fmt.Errorf("go %s: %v: %s", strings.Join(args, " "), err, tail(string(b), 1500))
	}
	ext := ""
	if goos == "windows" {
		ext = ".exe"
	}
	// go names the binary after the last path element that is not a major
	// version suffix; take whatever it installed
	built := ""
	for _, d := range []string{filepath.Join(gopath, "bin", goos+"_"+goarch), filepath.Join(gopath, "bin")} {
		if es, err := os.ReadDir(d); err == nil {
			for _, e := range es {
				if !e.IsDir() {
					built = filepath.Join(d, e.Name())
				}
			}
		}
		if built != "" {
			break
		}
	}
	if built == "" {
		return fmt.Errorf("go install produced no binary")
	}
	prog := path.Base(a.Program)
	if err := copyFile(built, filepath.Join(out, "bin", prog+ext)); err != nil {
		return err
	}
	layers := []string{"bin"}
	if n, err := a.copyApp(rootfs, filepath.Join(out, "app"), o.AppLimit); err != nil {
		return err
	} else if n > 0 {
		layers = []string{"app", "bin"}
	}
	entry := "/" + prog + ext
	wd := a.WorkingDir
	if goos == "windows" {
		entry = `C:\` + prog + ext
	}
	if wd == "" {
		wd = "/"
	}
	v := ocibuild.Variant{OS: goos, Arch: goarch, Layers: layers, Entrypoint: []string{entry}, Cmd: nonNil(a.nativeArgs(rootfs)),
		Env: a.env(""), WorkingDir: wd, Labels: a.labels("native")}
	if goos == "windows" {
		v.Base = "mcr.microsoft.com/windows/nanoserver:ltsc2022"
	}
	return writeVariant(out, &v)
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func buildFromSource(g *GoInfo, goos, goarch, gopath, modcache string, env []string) ([]byte, error) {
	dl := exec.Command("go", "mod", "download", "-json", g.InstallModule)
	dl.Env = env
	dl.Dir = gopath
	out, err := dl.Output()
	if err != nil {
		return out, fmt.Errorf("go mod download %s: %w", g.InstallModule, err)
	}
	var info struct{ Dir, Path string }
	if err := json.Unmarshal(out, &info); err != nil {
		return out, err
	}
	src := filepath.Join(gopath, "src-copy")
	if err := copyTree(info.Dir, src); err != nil {
		return nil, err
	}
	pkg, _, _ := strings.Cut(g.Install, "@")
	rel := "." + strings.TrimPrefix(pkg, info.Path)
	bin := filepath.Join(gopath, "bin", goos+"_"+goarch)
	os.MkdirAll(bin, 0o755)
	name := path.Base(pkg)
	if goos == "windows" {
		name += ".exe"
	}
	args := []string{"build", "-trimpath", "-o", filepath.Join(bin, name)}
	if v := g.Settings["-tags"]; v != "" {
		args = append(args, "-tags="+v)
	}
	if v := g.Settings["-ldflags"]; v != "" {
		args = append(args, "-ldflags="+v)
	}
	b := exec.Command("go", append(args, rel)...)
	b.Env = env
	b.Dir = src
	if out, err := b.CombinedOutput(); err == nil || !strings.HasPrefix(info.Path, "github.com/") {
		return out, err
	}
	// The module zip leaves out nested modules that replace directives point
	// at; the repository at the release tag has them.
	el := strings.Split(info.Path, "/")
	repo := "https://" + strings.Join(el[:3], "/")
	_, version, _ := strings.Cut(g.InstallModule, "@")
	sub := ""
	if len(el) > 3 {
		rest := el[3:]
		if regexp.MustCompile(`^v[0-9]+$`).MatchString(rest[len(rest)-1]) {
			rest = rest[:len(rest)-1]
		}
		sub = strings.Join(rest, "/")
	}
	tag := version
	if sub != "" {
		tag = sub + "/" + version
	}
	git := filepath.Join(gopath, "src-git")
	if out, err := exec.Command("git", "clone", "-q", "--depth", "1", "-b", tag, repo, git).CombinedOutput(); err != nil {
		return out, fmt.Errorf("git clone %s %s: %w", repo, tag, err)
	}
	b = exec.Command("go", append(args, rel)...)
	b.Env = env
	b.Dir = filepath.Join(git, filepath.FromSlash(sub))
	return b.CombinedOutput()
}

// swap puts a portable interpreter for the target next to the
// application files of the Linux image.
func (a *Analysis) swap(t, rootfs, out string, o Options) (string, error) {
	goos, goarch := split(t)
	want := path.Base(a.Program)
	if a.Launcher {
		want = "jshell" // a full JDK: launchers of build tools need javac
	}
	rel, got, err := FetchRuntime(a.Class, a.Version, t, filepath.Join(out, "runtime", "runtime"), want)
	if err != nil {
		return "", err
	}
	if a.Launcher {
		return "java " + got + " (launcher)", a.swapLauncher(goos, goarch, rel, rootfs, out, o)
	}
	interp := "/runtime/" + rel
	entryScript := ""
	if err := os.MkdirAll(filepath.Join(out, "app"), 0o755); err != nil {
		return "", err
	}
	if _, err := a.copyApp(rootfs, filepath.Join(out, "app"), o.AppLimit); err != nil {
		return "", err
	}
	wd := a.WorkingDir
	if wd == "" {
		wd = "/"
	}
	args := a.nativeArgs(rootfs)
	if _, isInterp := interpClass(path.Base(a.Program)); !isInterp && len(args) > 0 {
		// the program is a script with a shebang: it belongs to the entrypoint
		entryScript = args[0]
		args = args[1:]
	}
	binDir := path.Dir(interp) // image path: the runner maps PATH entries into the rootfs
	v := ocibuild.Variant{OS: goos, Arch: goarch, Layers: []string{"runtime", "app"},
		Entrypoint: []string{interp}, Cmd: nonNil(args), Env: a.env(binDir), WorkingDir: wd,
		Labels: a.labels(string(a.Class))}
	if goos == "windows" {
		v.Base = "mcr.microsoft.com/windows/nanoserver:ltsc2022"
		v.Entrypoint[0] = `C:` + strings.ReplaceAll(interp, "/", `\`)
	}
	if entryScript != "" {
		v.Entrypoint = append(v.Entrypoint, entryScript)
	}
	if err := writeVariant(out, &v); err != nil {
		return "", err
	}
	return string(a.Class) + " " + got, nil
}

// swapLauncher keeps a Java application's own shell launcher and its
// install tree, and points JAVA_HOME at a portable JDK.
func (a *Analysis) swapLauncher(goos, goarch, javaRel, rootfs, out string, o Options) error {
	home := "/runtime/" + path.Dir(path.Dir(javaRel)) // .../bin/jshell -> JDK home
	// the install tree: the launcher's directory, or its parent when it is bin/
	tree := path.Dir(a.Program)
	if path.Base(tree) == "bin" || path.Base(tree) == "scripts" || path.Base(tree) == "docker" {
		tree = path.Dir(tree)
	}
	switch tree {
	case "/", "/usr", "/usr/local", "/usr/bin", "/usr/local/bin", "/bin":
		tree = a.Program
	}
	if err := copyTree(filepath.Join(rootfs, filepath.FromSlash(tree)), filepath.Join(out, "app", filepath.FromSlash(tree))); err != nil {
		return err
	}
	if _, err := a.copyApp(rootfs, filepath.Join(out, "app"), o.AppLimit); err != nil {
		return err
	}
	var env []string
	for _, kv := range a.env("") {
		k, v, _ := strings.Cut(kv, "=")
		switch {
		case k == "JAVA_HOME":
			continue
		case strings.HasPrefix(v, tree+"/") || v == tree:
			kv = k + "=${UNC_ROOTFS}" + v // CATALINA_HOME=/usr/local/tomcat and the like
		}
		env = append(env, kv)
	}
	env = append(env, "JAVA_HOME=${UNC_ROOTFS}"+home, "PATH="+home+"/bin:/usr/bin:/bin")
	wd := a.WorkingDir
	if wd == "" {
		wd = "/"
	}
	v := ocibuild.Variant{OS: goos, Arch: goarch, Layers: []string{"runtime", "app"},
		Entrypoint: []string{a.Program}, Cmd: nonNil(a.nativeArgs(rootfs)), Env: env, WorkingDir: wd,
		Labels: a.labels("java-launcher")}
	return writeVariant(out, &v)
}

// emulate ships the whole Linux rootfs with blink, an x86-64 Linux
// emulator that runs as an ordinary process on the target.
func (a *Analysis) emulate(t, rootfs, out string, o Options) error {
	goos, goarch := split(t)
	if o.BlinkDir == "" {
		return fmt.Errorf("emulation needs --blink-dir with blink-%s-%s", goos, goarch)
	}
	ext := ""
	if goos == "windows" {
		ext = ".exe"
	}
	src := filepath.Join(o.BlinkDir, "blink-"+goos+"-"+goarch+ext)
	if _, err := os.Stat(src); err != nil {
		return fmt.Errorf("no blink build for %s: %w", t, err)
	}
	if err := copyFile(src, filepath.Join(out, "blink", "blink", "blink"+ext)); err != nil {
		return err
	}
	tree := filepath.Join(out, "linux", "linux")
	if err := copyTree(rootfs, tree); err != nil {
		return err
	}
	if err := relativeLinks(tree); err != nil {
		return err
	}
	if goos == "windows" {
		// symbolic links need a privilege on Windows and Cosmopolitan does
		// not always follow them; hard links work everywhere
		if err := materializeLinks(tree); err != nil {
			return err
		}
	}
	return writeEmulated(a, out, goos, goarch, ext, o.BlinkDir)
}

// relativeLinks rewrites absolute symbolic links in a rootfs tree to
// relative ones, so that they resolve inside the tree wherever it is
// unpacked (blink's overlay only applies to the guest's own system calls).
func relativeLinks(tree string) error {
	return filepath.Walk(tree, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			return err
		}
		t, err := os.Readlink(p)
		if err != nil || !strings.HasPrefix(t, "/") {
			return err
		}
		relDir, _ := filepath.Rel(tree, filepath.Dir(p))
		rel, err := filepath.Rel(filepath.Join("/", relDir), t)
		if err != nil {
			return err
		}
		os.Remove(p)
		return os.Symlink(rel, p)
	})
}

// materializeLinks replaces every symbolic link in tree by hard links:
// a link to a file becomes a hard link to it, a link to a directory a
// directory of hard links. Links that point outside the tree or nowhere
// are dropped.
func materializeLinks(tree string) error {
	for pass := 0; pass < 8; pass++ {
		var links []string
		filepath.Walk(tree, func(p string, fi os.FileInfo, err error) error {
			if err == nil && fi.Mode()&os.ModeSymlink != 0 {
				links = append(links, p)
			}
			return nil
		})
		if len(links) == 0 {
			return nil
		}
		for _, l := range links {
			t, err := filepath.EvalSymlinks(l)
			os.Remove(l)
			if err != nil || (t != tree && !strings.HasPrefix(t, tree+string(os.PathSeparator))) {
				continue
			}
			if strings.HasPrefix(l, t+string(os.PathSeparator)) {
				continue // a link to its own ancestor (/usr/bin/X11 -> .) would recurse
			}
			fi, err := os.Stat(t)
			if err != nil {
				continue
			}
			if !fi.IsDir() {
				if err := os.Link(t, l); err != nil {
					return err
				}
				continue
			}
			err = filepath.Walk(t, func(p string, fi os.FileInfo, err error) error {
				if err != nil {
					return err
				}
				rel, _ := filepath.Rel(t, p)
				d := filepath.Join(l, rel)
				switch {
				case fi.Mode()&os.ModeSymlink != 0: // resolved in the next pass
					tt, _ := os.Readlink(p)
					return os.Symlink(tt, d)
				case fi.IsDir():
					return os.MkdirAll(d, 0o755)
				default:
					return os.Link(p, d)
				}
			})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func writeEmulated(a *Analysis, out, goos, goarch, ext, blinkDir string) error {
	entry := "/blink/blink" + ext
	if goos == "windows" {
		entry = `C:\blink\blink` + ext
	}
	prog := a.Invoke
	if prog == "" {
		prog = a.Program
	}
	// The blink build job may record flags that worked on its host next to
	// the binary (blink-<os>-<arch>.flags), e.g. -m, which turns off the
	// linear memory that glibc's 4 KiB-aligned segments need.
	var flags []string
	if b, err := os.ReadFile(filepath.Join(blinkDir, "blink-"+goos+"-"+goarch+ext+".flags")); err == nil {
		flags = strings.Fields(string(b))
	}
	// the overlay is relative to the working directory (the rootfs), so no
	// host path has to pass through Cosmopolitan's path translation on Windows
	argv := append(append([]string{entry}, flags...), "-C", "linux", prog)
	v := ocibuild.Variant{OS: goos, Arch: goarch, Layers: []string{"linux", "blink"}, Entrypoint: argv, Cmd: nonNil(a.Args),
		Env: a.Env, WorkingDir: "/", Labels: a.labels("blink")}
	if goos == "windows" {
		v.Base = "mcr.microsoft.com/windows/nanoserver:ltsc2022"
	}
	return writeVariant(out, &v)
}

// nativeArgs prefixes absolute paths in the arguments that exist in the
// image with ${UNC_ROOTFS}, so that a native process opens the copy in the
// rootfs rather than the host's file (the runner expands it, empty in a
// chroot or jail).
func (a *Analysis) nativeArgs(rootfs string) []string {
	out := make([]string, len(a.Args))
	for i, arg := range a.Args {
		out[i] = arg
		pre, p := "", arg
		if k, v, ok := strings.Cut(arg, "="); ok && strings.HasPrefix(arg, "-") {
			pre, p = k+"=", v
		}
		if strings.HasPrefix(p, "/") {
			if _, err := os.Lstat(filepath.Join(rootfs, filepath.FromSlash(p))); err == nil {
				out[i] = pre + "${UNC_ROOTFS}" + p
			}
		}
	}
	return out
}

// copyApp copies what the program needs from the Linux image: the working
// directory tree (when it is not /) and every argument that names a file or
// directory. It returns how many bytes it copied.
func (a *Analysis) copyApp(rootfs, dst string, limit int64) (int64, error) {
	var paths []string
	if wd := a.WorkingDir; wd != "" && wd != "/" {
		paths = append(paths, wd)
	}
	for _, arg := range a.Args {
		if v, ok := strings.CutPrefix(arg, "--"); ok && strings.Contains(v, "=") {
			_, arg, _ = strings.Cut(v, "=")
		}
		p := arg
		if !strings.HasPrefix(p, "/") {
			if !strings.Contains(p, "/") && !strings.Contains(p, ".") {
				continue
			}
			p = path.Join("/", a.WorkingDir, p)
		}
		if _, err := os.Lstat(filepath.Join(rootfs, filepath.FromSlash(p))); err == nil {
			paths = append(paths, p)
		}
	}
	var total int64
	for _, p := range paths {
		src := filepath.Join(rootfs, filepath.FromSlash(p))
		if !strings.HasPrefix(src, rootfs) || src == rootfs {
			continue
		}
		total += dirSize(src)
		if total > limit {
			return total, fmt.Errorf("application files exceed %d MiB", limit>>20)
		}
		if err := copyTree(src, filepath.Join(dst, filepath.FromSlash(p))); err != nil {
			return total, err
		}
	}
	return total, nil
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, _ := in.Stat()
	w, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, fi.Mode().Perm()|0o200)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, in)
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	return err
}

func copyTree(src, dst string) error {
	type seen struct {
		dst string
		fi  os.FileInfo
	}
	bySize := map[int64][]seen{} // keep hard links (busybox has hundreds)
	return filepath.Walk(src, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		d := filepath.Join(dst, rel)
		switch {
		case fi.Mode()&os.ModeSymlink != 0:
			l, err := os.Readlink(p)
			if err != nil {
				return err
			}
			os.MkdirAll(filepath.Dir(d), 0o755)
			os.Remove(d)
			return os.Symlink(l, d)
		case fi.IsDir():
			return os.MkdirAll(d, fi.Mode().Perm()|0o700)
		case fi.Mode().IsRegular():
			for _, o := range bySize[fi.Size()] {
				if os.SameFile(o.fi, fi) {
					os.Remove(d)
					return os.Link(o.dst, d)
				}
			}
			bySize[fi.Size()] = append(bySize[fi.Size()], seen{d, fi})
			return copyFile(p, d)
		}
		return nil
	})
}

func dirSize(p string) int64 {
	var n int64
	var seen []os.FileInfo
	filepath.Walk(p, func(_ string, fi os.FileInfo, err error) error {
		if err != nil || !fi.Mode().IsRegular() {
			return nil
		}
		for _, o := range seen {
			if o.Size() == fi.Size() && os.SameFile(o, fi) {
				return nil
			}
		}
		if fi.Size() > 0 {
			seen = append(seen, fi)
		}
		n += fi.Size()
		return nil
	})
	return n
}

func tail(s string, n int) string {
	var keep []string
	for _, l := range strings.Split(s, "\n") {
		if !strings.HasPrefix(l, "go: downloading ") && !strings.HasPrefix(l, "go: finding ") {
			keep = append(keep, l)
		}
	}
	s = strings.Join(keep, "\n")
	if len(s) > n {
		return "..." + s[len(s)-n:]
	}
	return s
}
