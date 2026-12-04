package convert

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Portable interpreter builds the swap method downloads:
//   - CPython: astral-sh/python-build-standalone (install_only_stripped)
//   - Node.js: the official nodejs.org archives
//   - Java: Eclipse Temurin JREs through the Adoptium API
//   - PHP: static-php-cli builds from dl.static-php.dev
// None of them publishes FreeBSD or illumos builds.

func runtimeAvailable(c Class, target string) bool {
	switch c {
	case ClassPython, ClassNode, ClassJava, ClassPHP:
		return target == "darwin/arm64" || target == "windows/amd64"
	}
	return false
}

var interpName = map[Class]string{ClassPython: "python3", ClassNode: "node", ClassJava: "java", ClassPHP: "php"}

// FetchRuntime downloads a portable interpreter for target close to the
// image's version into dir and returns the interpreter's path relative to
// dir, plus the version it got.
func FetchRuntime(c Class, version, target, dir, program string) (string, string, error) {
	jdk := c == ClassJava && program == "jshell"
	url, got, err := runtimeURL(c, version, target)
	if jdk {
		url = strings.Replace(url, "/jre/", "/jdk/", 1)
	}
	if err != nil {
		return "", "", err
	}
	if err := download(url, dir); err != nil {
		return "", "", fmt.Errorf("%s: %w", url, err)
	}
	name := interpName[c]
	if jdk {
		name = "jshell"
	}
	if strings.HasPrefix(target, "windows/") {
		name = strings.TrimSuffix(name, "3") + ".exe"
	}
	var best string
	filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() || fi.Name() != name {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if best == "" || len(rel) < len(best) {
			best = rel
		}
		return nil
	})
	if best == "" {
		return "", "", fmt.Errorf("%s not found in %s", name, url)
	}
	return best, got, nil
}

func runtimeURL(c Class, version, target string) (string, string, error) {
	mm := majorMinor(version)
	win := strings.HasPrefix(target, "windows/")
	switch c {
	case ClassPython:
		var rel struct {
			Assets []struct {
				Name string `json:"name"`
				URL  string `json:"browser_download_url"`
			} `json:"assets"`
		}
		if err := getJSON("https://api.github.com/repos/astral-sh/python-build-standalone/releases/latest", &rel); err != nil {
			return "", "", err
		}
		triple := "aarch64-apple-darwin"
		if win {
			triple = "x86_64-pc-windows-msvc"
		}
		re := regexp.MustCompile(`^cpython-(` + regexp.QuoteMeta(mm) + `\.[0-9]+)\+[0-9]+-` + triple + `-install_only_stripped\.tar\.gz$`)
		for _, a := range rel.Assets {
			if m := re.FindStringSubmatch(a.Name); m != nil {
				return a.URL, m[1], nil
			}
		}
		// no build of that minor version (a pre-release image): take the newest
		anyRE := regexp.MustCompile(`^cpython-([0-9]+\.[0-9]+\.[0-9]+)\+[0-9]+-` + triple + `-install_only_stripped\.tar\.gz$`)
		bestURL, best := "", ""
		for _, a := range rel.Assets {
			if m := anyRE.FindStringSubmatch(a.Name); m != nil && (best == "" || versionLess(best, m[1])) {
				bestURL, best = a.URL, m[1]
			}
		}
		if best != "" {
			return bestURL, best + " (image has " + version + ")", nil
		}
		return "", "", fmt.Errorf("no python-build-standalone build of %s for %s", mm, target)
	case ClassNode:
		var idx []struct {
			Version string   `json:"version"`
			Files   []string `json:"files"`
		}
		if err := getJSON("https://nodejs.org/dist/index.json", &idx); err != nil {
			return "", "", err
		}
		file, suffix := "osx-arm64-tar", "darwin-arm64.tar.gz"
		if win {
			file, suffix = "win-x64-zip", "win-x64.zip"
		}
		major := strings.SplitN(strings.TrimPrefix(version, "v"), ".", 2)[0]
		pick := ""
		for _, r := range idx { // newest first
			v := strings.TrimPrefix(r.Version, "v")
			if !contains(r.Files, file) {
				continue
			}
			if v == strings.TrimPrefix(version, "v") {
				pick = v
				break
			}
			if pick == "" && strings.SplitN(v, ".", 2)[0] == major {
				pick = v
			}
		}
		if pick == "" {
			return "", "", fmt.Errorf("no Node.js %s build for %s", major, target)
		}
		return fmt.Sprintf("https://nodejs.org/dist/v%s/node-v%s-%s", pick, pick, suffix), pick, nil
	case ClassJava:
		feature := regexp.MustCompile(`[0-9]+`).FindString(strings.TrimPrefix(version, "jdk-"))
		if feature == "" {
			return "", "", fmt.Errorf("cannot read a Java version from %q", version)
		}
		osName, arch := "mac", "aarch64"
		if win {
			osName, arch = "windows", "x64"
		}
		u := fmt.Sprintf("https://api.adoptium.net/v3/binary/latest/%s/ga/%s/%s/jre/hotspot/normal/eclipse", feature, osName, arch)
		return u, feature, nil
	case ClassPHP:
		list, suffix := "https://dl.static-php.dev/static-php-cli/common/", "-cli-macos-aarch64.tar.gz"
		if win {
			list, suffix = "https://dl.static-php.dev/static-php-cli/windows/spc-max/", "-cli-win.zip"
		}
		body, err := getText(list)
		if err != nil {
			return "", "", err
		}
		re := regexp.MustCompile(`php-(` + regexp.QuoteMeta(mm) + `\.[0-9]+)` + regexp.QuoteMeta(suffix))
		var vs []string
		for _, m := range re.FindAllStringSubmatch(body, -1) {
			vs = append(vs, m[1])
		}
		note := ""
		if len(vs) == 0 { // a newer PHP than static-php-cli publishes: take its newest
			for _, m := range regexp.MustCompile(`php-([0-9]+\.[0-9]+\.[0-9]+)`+regexp.QuoteMeta(suffix)).FindAllStringSubmatch(body, -1) {
				vs = append(vs, m[1])
			}
			note = " (image has " + version + ")"
		}
		if len(vs) == 0 {
			return "", "", fmt.Errorf("no static PHP %s build for %s", mm, target)
		}
		sort.Slice(vs, func(i, j int) bool { return versionLess(vs[i], vs[j]) })
		v := vs[len(vs)-1]
		return list + "php-" + v + suffix, v + note, nil
	}
	return "", "", fmt.Errorf("no portable runtime for %s", c)
}

func majorMinor(v string) string {
	m := regexp.MustCompile(`[0-9]+\.[0-9]+`).FindString(v)
	return m
}

func versionLess(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) && i < len(pb); i++ {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			return x < y
		}
	}
	return len(pa) < len(pb)
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

func get(url string) (*http.Response, error) {
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("User-Agent", "uncontained-convert")
	if t := os.Getenv("GITHUB_TOKEN"); t != "" && strings.HasPrefix(url, "https://api.github.com/") {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return resp, nil
}

func getJSON(url string, v any) error {
	resp, err := get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(resp.Body).Decode(v)
}

func getText(url string) (string, error) {
	resp, err := get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

// download fetches a .tar.gz or .zip and unpacks it into dir.
func download(url, dir string) error {
	resp, err := get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	f, err := os.CreateTemp("", "unc-runtime-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	n, err := io.Copy(f, resp.Body)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	magic := make([]byte, 2)
	f.ReadAt(magic, 0)
	if string(magic) == "PK" {
		return unzip(f, n, dir)
	}
	f.Seek(0, 0)
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	return untar(tar.NewReader(gz), dir)
}

func safeJoin(dir, name string) (string, error) {
	p := filepath.Join(dir, filepath.FromSlash(name))
	if p != dir && !strings.HasPrefix(p, dir+string(os.PathSeparator)) {
		return "", fmt.Errorf("unsafe path %q", name)
	}
	return p, nil
}

func untar(tr *tar.Reader, dir string) error {
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		p, err := safeJoin(dir, h.Name)
		if err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			os.MkdirAll(p, 0o755)
		case tar.TypeReg:
			os.MkdirAll(filepath.Dir(p), 0o755)
			w, err := os.OpenFile(p, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, os.FileMode(h.Mode&0o777|0o200))
			if err != nil {
				return err
			}
			_, err = io.Copy(w, tr)
			w.Close()
			if err != nil {
				return err
			}
		case tar.TypeSymlink:
			os.MkdirAll(filepath.Dir(p), 0o755)
			os.Remove(p)
			if err := os.Symlink(h.Linkname, p); err != nil {
				return err
			}
		case tar.TypeLink:
			src, err := safeJoin(dir, h.Linkname)
			if err != nil {
				return err
			}
			os.Remove(p)
			if err := os.Link(src, p); err != nil {
				return err
			}
		}
	}
}

func unzip(f *os.File, n int64, dir string) error {
	zr, err := zip.NewReader(f, n)
	if err != nil {
		return err
	}
	for _, zf := range zr.File {
		p, err := safeJoin(dir, zf.Name)
		if err != nil {
			return err
		}
		if zf.FileInfo().IsDir() {
			os.MkdirAll(p, 0o755)
			continue
		}
		os.MkdirAll(filepath.Dir(p), 0o755)
		r, err := zf.Open()
		if err != nil {
			return err
		}
		w, err := os.OpenFile(p, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
		if err != nil {
			r.Close()
			return err
		}
		_, err = io.Copy(w, r)
		r.Close()
		w.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
