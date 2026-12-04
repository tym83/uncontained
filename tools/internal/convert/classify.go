// Package convert turns a Linux container image into native variants for
// other operating systems. It first classifies what the image runs (a Go
// program, an interpreter with an application, a native ELF program, a
// shell), then picks a method per target: rebuild a Go program from the
// module its binary was built from, swap the Linux interpreter for a
// portable build for the target, or run the Linux program under an
// x86-64 emulator (blink).
package convert

import (
	"archive/tar"
	"bytes"
	"debug/buildinfo"
	"debug/elf"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strings"

	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/tym83/uncontained/tools/internal/ocirun"
)

// Class is what an image runs.
type Class string

const (
	ClassGo      Class = "go"      // a Go binary with build info
	ClassPython  Class = "python"  // CPython + application
	ClassNode    Class = "node"    // Node.js + application
	ClassJava    Class = "java"    // a JVM + application
	ClassPHP     Class = "php"     // PHP + application
	ClassRuby    Class = "ruby"    // Ruby + application
	ClassNative  Class = "native"  // a C/C++/Rust ELF program
	ClassShell   Class = "shell"   // the image runs a shell (base OS images)
	ClassUnknown Class = "unknown" // nothing runnable was found
)

// Method is how a target variant is made.
type Method string

const (
	MethodRebuild Method = "rebuild"     // go install module@version for the target
	MethodSwap    Method = "interpreter" // portable interpreter + the application files
	MethodEmulate Method = "emulate"     // the Linux rootfs under blink
	MethodNone    Method = "none"
)

// Targets are the platforms convert makes variants for by default.
var Targets = []string{"darwin/arm64", "windows/amd64", "freebsd/amd64", "openbsd/amd64", "netbsd/amd64", "illumos/amd64"}

// Analysis is the result of Classify.
type Analysis struct {
	Ref        string   `json:"ref"`
	Digest     string   `json:"digest,omitempty"`
	Class      Class    `json:"class"`
	Argv       []string `json:"argv"`              // entrypoint + cmd as configured
	Program    string   `json:"program,omitempty"` // the resolved file that does the work
	Invoke     string   `json:"invoke,omitempty"`  // the path it is started by (busybox applets differ only by it)
	Args       []string `json:"args,omitempty"`    // its arguments
	WorkingDir string   `json:"workingDir,omitempty"`
	Env        []string `json:"env,omitempty"`
	Skipped    []string `json:"skipped,omitempty"` // wrapper scripts and tools stepped over
	Version    string   `json:"version,omitempty"` // interpreter version (from env) or Go module version
	Go         *GoInfo  `json:"go,omitempty"`
	ELF        string   `json:"elf,omitempty"` // static, dynamic, or the interpreter path
	NativeExt  int      `json:"nativeExtensions,omitempty"`
	// Launcher marks a Java application started by a shell script
	// (catalina.sh, zkServer.sh): the script runs as is with a portable JDK.
	Launcher bool              `json:"launcher,omitempty"`
	Methods  map[string]Method `json:"methods"`
	Notes    []string          `json:"notes,omitempty"`
	Size     int64             `json:"size"`
}

// GoInfo is what the Go binary's build info says about its source.
type GoInfo struct {
	GoVersion string            `json:"goVersion"`
	Path      string            `json:"path"`   // package path of main
	Module    string            `json:"module"` // main module path
	Version   string            `json:"version"`
	Settings  map[string]string `json:"settings,omitempty"`
	// Install is what convert passes to go install: Path@Version, or, for a
	// main module that cannot be fetched (xcaddy's "caddy"), the command of
	// the dependency named like the program.
	Install string `json:"install,omitempty"`
	// InstallModule is the module that provides Install, for building from
	// its source when go install refuses (replace directives in go.mod).
	InstallModule string `json:"installModule,omitempty"`
}

type entry struct {
	typ  byte
	link string
	mode int64
	size int64
	head []byte
}

type fsView struct {
	files map[string]*entry
}

var wrappers = map[string]int{ // name → arguments it consumes before the real command
	"tini": 0, "dumb-init": 0, "catatonit": 0, "gosu": 1, "su-exec": 1, "chroot": 1,
	"setpriv": 0, "env": 0, "exec": 0, "--": 0, "-g": 0, "-s": 0,
}

var interpRE = map[Class]*regexp.Regexp{
	ClassPython: regexp.MustCompile(`^python[0-9.]*$`),
	ClassNode:   regexp.MustCompile(`^(node|nodejs)$`),
	ClassJava:   regexp.MustCompile(`^(java|jshell)$`),
	ClassPHP:    regexp.MustCompile(`^php(-fpm|-cgi|[0-9.]*)?$`),
	ClassRuby:   regexp.MustCompile(`^ruby[0-9.]*$`),
}

var versionEnv = map[Class][]string{
	ClassPython: {"PYTHON_VERSION"},
	ClassNode:   {"NODE_VERSION"},
	ClassJava:   {"JAVA_VERSION"},
	ClassPHP:    {"PHP_VERSION"},
	ClassRuby:   {"RUBY_VERSION"},
}

// Classify pulls the linux/amd64 variant of ref and works out what it runs.
func Classify(ref string) (*Analysis, v1.Image, error) {
	img, err := ocirun.Pull(ref, v1.Platform{OS: "linux", Architecture: "amd64"})
	if err != nil {
		return nil, nil, err
	}
	a, err := classifyImage(ref, img)
	return a, img, err
}

func classifyImage(ref string, img v1.Image) (*Analysis, error) {
	cf, err := img.ConfigFile()
	if err != nil {
		return nil, err
	}
	a := &Analysis{Ref: ref, Class: ClassUnknown, WorkingDir: cf.Config.WorkingDir, Env: cf.Config.Env, Methods: map[string]Method{}}
	if d, err := img.Digest(); err == nil {
		a.Digest = d.String()
	}
	if ls, err := img.Layers(); err == nil {
		for _, l := range ls {
			if s, err := l.Size(); err == nil {
				a.Size += s
			}
		}
	}
	a.Argv = append(append([]string{}, cf.Config.Entrypoint...), cf.Config.Cmd...)

	fs := &fsView{files: map[string]*entry{}}
	err = ocirun.ForEachEntry(img, func(_ int, h *tar.Header, r io.Reader) error {
		p := clean(h.Name)
		dir, base := path.Split(p)
		if base == ".wh..wh..opq" {
			for k := range fs.files {
				if strings.HasPrefix(k, dir) {
					delete(fs.files, k)
				}
			}
			return nil
		}
		if strings.HasPrefix(base, ".wh.") {
			gone := path.Join(dir, strings.TrimPrefix(base, ".wh."))
			for k := range fs.files {
				if k == gone || strings.HasPrefix(k, gone+"/") {
					delete(fs.files, k)
				}
			}
			return nil
		}
		e := &entry{typ: h.Typeflag, link: h.Linkname, mode: h.Mode, size: h.Size}
		if h.Typeflag == tar.TypeReg && h.Size > 0 {
			buf := make([]byte, 256)
			n, _ := io.ReadFull(r, buf)
			e.head = buf[:n]
			if bytes.HasPrefix(e.head, []byte("#!")) && h.Size <= 64<<10 { // keep whole scripts
				rest, _ := io.ReadAll(r)
				e.head = append(e.head, rest...)
			}
		}
		fs.files[p] = e
		return nil
	})
	if err != nil {
		return nil, err
	}

	pathDirs := []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"}
	for _, kv := range cf.Config.Env {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			pathDirs = strings.Split(v, ":")
		}
	}

	argv := append([]string{}, a.Argv...)
	hops, lastScript := 0, ""
	for i := 0; i < len(argv); i++ {
		tok := argv[i]
		base := path.Base(tok)
		if n, ok := wrappers[base]; ok {
			a.Skipped = append(a.Skipped, tok)
			i += n
			continue
		}
		if strings.HasPrefix(tok, "-") { // options of a skipped wrapper
			continue
		}
		if (base == "sh" || base == "bash" || base == "ash") && i+2 < len(argv) && argv[i+1] == "-c" {
			a.Skipped = append(a.Skipped, tok+" -c")
			words := strings.Fields(strings.TrimPrefix(argv[i+2], "exec "))
			argv = append(append(argv[:i:i], words...), argv[i+3:]...)
			i--
			continue
		}
		invoked, file, e := fs.resolve(tok, a.WorkingDir, pathDirs)
		if e == nil {
			a.Notes = append(a.Notes, "not found in the image: "+tok)
			if lastScript != "" { // the script's exec target is not there: the script is the program
				a.Class, a.Program, a.Invoke, a.Args = ClassShell, lastScript, lastScript, nil
			}
			break
		}
		a.Invoke = invoked
		if bytes.HasPrefix(e.head, []byte("#!")) {
			interp := shebang(e.head)
			if c, ok := interpClass(interp); ok {
				a.setInterp(c, file, append([]string{file}, argv[i+1:]...))
				break
			}
			if i+1 < len(argv) && bytes.Contains(e.head, []byte("$@")) { // a docker-entrypoint.sh that ends in exec "$@"
				lastScript = file
				a.Skipped = append(a.Skipped, file)
				// `set -- prog "$@"` when the first argument is not a command (registry, nginx)
				if m := setRE.FindSubmatch(e.head); m != nil && !looksLikeCommand(fs, argv[i+1], a.WorkingDir, pathDirs) {
					argv = append(append(argv[:i+1:i+1], strings.Fields(string(m[1]))...), argv[i+1:]...)
				}
				continue
			}
			if words := lastExec(e.head); len(words) > 0 && hops < 4 { // a wrapper script ending in exec prog ...
				hops++
				lastScript = file
				a.Skipped = append(a.Skipped, file)
				argv = append(append(argv[:i+1:i+1], words...), argv[i+1:]...)
				continue
			}
			a.Class, a.Program, a.Args = ClassShell, file, argv[i+1:]
			a.ELF = "script:" + interp
			break
		}
		if !bytes.HasPrefix(e.head, []byte("\x7fELF")) {
			a.Notes = append(a.Notes, "not an executable: "+file)
			break
		}
		if c, ok := interpClass(path.Base(file)); ok {
			a.setInterp(c, file, argv[i+1:])
			break
		}
		if isShell(path.Base(file)) || isShell(base) {
			a.Class, a.Program, a.Args = ClassShell, file, argv[i+1:]
			break
		}
		a.Program, a.Args = file, argv[i+1:]
		a.Class = ClassNative
		break
	}
	if a.Class == ClassUnknown && lastScript != "" {
		a.Class, a.Program, a.Invoke, a.Args = ClassShell, lastScript, lastScript, nil
		a.note("the last script runs a program it computes at run time")
	}
	if a.Class == ClassShell && strings.HasPrefix(a.ELF, "script:") || a.Class == ClassShell && a.Program == lastScript && lastScript != "" {
		// a shell launcher in an image that carries a JDK is a Java application
		for _, kv := range a.Env {
			k, v, _ := strings.Cut(kv, "=")
			if k == "JAVA_VERSION" || (k == "JAVA_HOME" && a.Version == "") {
				a.Class, a.Launcher = ClassJava, true
				if k == "JAVA_VERSION" {
					a.Version = v
				}
			}
		}
		if a.Launcher && a.Version == "" {
			a.Version = "21"
			a.note("no JAVA_VERSION in the image: assuming Java 21")
		}
	}
	if a.Program == "" && a.Class == ClassUnknown && len(a.Argv) == 0 {
		a.Notes = append(a.Notes, "no entrypoint or cmd")
	}

	// A second pass reads the whole program file: Go build info and ELF interpreter.
	if a.Class == ClassNative || a.Class == ClassShell {
		if data, err := readFile(img, a.Program); err == nil && bytes.HasPrefix(data, []byte("\x7fELF")) {
			if bi, err := buildinfo.Read(bytes.NewReader(data)); err == nil {
				a.Class = ClassGo
				g := &GoInfo{GoVersion: bi.GoVersion, Path: bi.Path, Module: bi.Main.Path, Version: bi.Main.Version, Settings: map[string]string{}}
				for _, s := range bi.Settings {
					g.Settings[s.Key] = s.Value
				}
				g.Install, g.InstallModule = goInstallTarget(bi, path.Base(a.Program))
				a.Go, a.Version = g, g.Version
			}
			if ef, err := elf.NewFile(bytes.NewReader(data)); err == nil {
				a.ELF = "static"
				for _, p := range ef.Progs {
					if p.Type == elf.PT_INTERP {
						b := make([]byte, p.Filesz)
						p.ReadAt(b, 0)
						a.ELF = "dynamic:" + strings.TrimRight(string(b), "\x00")
					}
				}
			}
		}
	}
	if a.Class == ClassPython || a.Class == ClassNode || a.Class == ClassRuby || a.Class == ClassPHP {
		ext := map[Class]string{ClassPython: ".so", ClassNode: ".node", ClassRuby: ".so", ClassPHP: ".so"}[a.Class]
		if wd := a.WorkingDir; wd != "" && wd != "/" {
			for p, e := range fs.files {
				if e.typ == tar.TypeReg && strings.HasPrefix(p, clean(wd)+"/") && strings.HasSuffix(p, ext) {
					a.NativeExt++
				}
			}
		}
		if a.NativeExt > 0 {
			a.Notes = append(a.Notes, fmt.Sprintf("%d native extension modules in the application: they must be rebuilt for each target", a.NativeExt))
		}
	}
	a.planMethods()
	return a, nil
}

// goInstallTarget returns pkg@version for go install and module@version
// of the module that provides it, or "".
func goInstallTarget(bi *buildinfo.BuildInfo, prog string) (string, string) {
	fetchable := func(p string) bool { return strings.Contains(strings.SplitN(p, "/", 2)[0], ".") }
	if fetchable(bi.Path) {
		v := bi.Main.Version
		if v == "(devel)" || v == "" {
			for _, s := range bi.Settings {
				if s.Key == "vcs.revision" {
					v = s.Value
				}
			}
		}
		if v != "" && v != "(devel)" {
			return bi.Path + "@" + v, bi.Main.Path + "@" + v
		}
	}
	// a wrapper main module (xcaddy and the like): the dependency named
	// after the program usually has cmd/<prog>
	for _, d := range bi.Deps {
		el := strings.Split(d.Path, "/")
		last := el[len(el)-1]
		if regexp.MustCompile(`^v[0-9]+$`).MatchString(last) && len(el) > 1 {
			last = el[len(el)-2]
		}
		if last == prog && fetchable(d.Path) {
			if d.Replace != nil {
				d = d.Replace
			}
			return d.Path + "/cmd/" + prog + "@" + d.Version, d.Path + "@" + d.Version
		}
	}
	return "", ""
}

func (a *Analysis) setInterp(c Class, program string, args []string) {
	a.Class, a.Program, a.Args = c, program, args
	for _, k := range versionEnv[c] {
		for _, kv := range a.Env {
			if v, ok := strings.CutPrefix(kv, k+"="); ok {
				a.Version = v
			}
		}
	}
}

// planMethods decides, per target, how a variant can be made.
func (a *Analysis) planMethods() {
	for _, t := range Targets {
		m := MethodNone
		switch a.Class {
		case ClassGo:
			m = MethodRebuild
			if a.Go.Install == "" {
				m = MethodEmulate
				a.note("Go binary whose source cannot be located from its build info")
			}
		case ClassPython, ClassNode, ClassJava, ClassPHP:
			if a.Launcher && t == "windows/amd64" { // the launcher needs a POSIX shell
				m = MethodEmulate
			} else if a.Launcher && t == "darwin/arm64" {
				m = MethodSwap
			} else if runtimeAvailable(a.Class, t) {
				m = MethodSwap
			} else {
				m = MethodEmulate
			}
		case ClassNative, ClassShell, ClassRuby:
			m = MethodEmulate
		}
		a.Methods[t] = m
	}
	if len(a.Skipped) > 0 && a.Class != ClassUnknown {
		a.note("entrypoint wrappers are not carried over: " + strings.Join(a.Skipped, ", "))
	}
}

func (a *Analysis) note(s string) {
	for _, n := range a.Notes {
		if n == s {
			return
		}
	}
	a.Notes = append(a.Notes, s)
}

func interpClass(s string) (Class, bool) {
	f := strings.Fields(s)
	if len(f) == 0 {
		return "", false
	}
	name := path.Base(f[0])
	if name == "env" && len(f) > 1 {
		name = f[len(f)-1]
	}
	keys := make([]string, 0, len(interpRE))
	for c := range interpRE {
		keys = append(keys, string(c))
	}
	sort.Strings(keys)
	for _, k := range keys {
		if interpRE[Class(k)].MatchString(name) {
			return Class(k), true
		}
	}
	return "", false
}

var setRE = regexp.MustCompile(`set -- ([A-Za-z][\w.-]*(?: [a-z][\w-]*)?) "\$@"`)

func looksLikeCommand(fs *fsView, tok, wd string, pathDirs []string) bool {
	if strings.HasPrefix(tok, "-") {
		return false
	}
	_, _, e := fs.resolve(tok, wd, pathDirs)
	return e != nil && e.mode&0o111 != 0
}

var execRE = regexp.MustCompile(`(?m)^\s*exec\s+(.+)$`)

// lastExec returns the words of the last `exec prog args` line of a shell
// script whose program is a literal (not "$@" or a variable).
func lastExec(script []byte) []string {
	script = bytes.ReplaceAll(script, []byte("\\\n"), []byte(" "))
	ms := execRE.FindAllSubmatch(script, -1)
	for i := len(ms) - 1; i >= 0; i-- {
		words := strings.Fields(strings.NewReplacer(`"`, "", `'`, "").Replace(string(ms[i][1])))
		for len(words) > 0 {
			n, isWrapper := wrappers[path.Base(words[0])]
			if !isWrapper && !strings.Contains(words[0], "=") && !strings.HasPrefix(words[0], "-") {
				break
			}
			if n+1 > len(words) {
				words = nil
				break
			}
			words = words[n+1:]
		}
		if len(words) == 0 || strings.ContainsAny(words[0], "$`<>|&;(") {
			continue
		}
		var out []string
		for _, w := range words {
			if strings.ContainsAny(w, "$`<>|&;") {
				break
			}
			out = append(out, w)
		}
		return out
	}
	return nil
}

func isShell(b string) bool {
	switch b {
	case "sh", "bash", "ash", "busybox", "dash", "zsh":
		return true
	}
	return false
}

func shebang(head []byte) string {
	line, _, _ := bytes.Cut(head[2:], []byte("\n"))
	return strings.TrimSpace(string(line))
}

func clean(p string) string { return path.Clean("/" + strings.TrimPrefix(p, "./")) }

// resolve finds tok in the image like execve with PATH would, following
// symbolic and hard links.
func (fs *fsView) resolve(tok, wd string, pathDirs []string) (string, string, *entry) {
	var cands []string
	switch {
	case strings.HasPrefix(tok, "/"):
		cands = []string{tok}
	case strings.Contains(tok, "/"):
		cands = []string{path.Join("/", wd, tok)}
	default:
		for _, d := range pathDirs {
			cands = append(cands, path.Join(d, tok))
		}
	}
	for _, c := range cands {
		if p, e := fs.follow(clean(c), 0); e != nil && e.typ == tar.TypeReg {
			return clean(c), p, e
		}
	}
	return "", "", nil
}

func (fs *fsView) follow(p string, depth int) (string, *entry) {
	if depth > 16 {
		return "", nil
	}
	// resolve symlinked parent directories too
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
	cur := "/"
	for i, part := range parts {
		next := path.Join(cur, part)
		e := fs.files[next]
		if e == nil {
			return "", nil
		}
		if e.typ == tar.TypeSymlink {
			t := e.link
			if !strings.HasPrefix(t, "/") {
				t = path.Join(cur, t)
			}
			rest := path.Join(append([]string{clean(t)}, parts[i+1:]...)...)
			return fs.follow(rest, depth+1)
		}
		if e.typ == tar.TypeLink {
			return fs.follow(path.Join(append([]string{clean(e.link)}, parts[i+1:]...)...), depth+1)
		}
		cur = next
	}
	return cur, fs.files[cur]
}

// readFile returns the contents of an image path (last layer wins).
func readFile(img v1.Image, p string) ([]byte, error) {
	var data []byte
	err := ocirun.ForEachEntry(img, func(_ int, h *tar.Header, r io.Reader) error {
		if clean(h.Name) == p && h.Typeflag == tar.TypeReg {
			b, err := io.ReadAll(r)
			if err != nil {
				return err
			}
			data = b
		}
		return nil
	})
	if err == nil && data == nil {
		err = fmt.Errorf("%s: not a regular file in the image", p)
	}
	return data, err
}
