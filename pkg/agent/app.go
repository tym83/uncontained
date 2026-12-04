//go:build !js

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
)

// The app driver starts installed applications. Chrome is the first one:
// the agent finds it, reports "app:google-chrome@<major>", starts it with
// its own profile in the state directory and the DevTools protocol on a
// local port, and saves the open tabs as the checkpoint (the chrome-cdp
// state adapter). On another machine the tabs open again.

func init() {
	discoverApps = func() []string {
		var caps []string
		if _, major := findChrome(); major != "" {
			caps = append(caps, "app:google-chrome@"+major)
		}
		return caps
	}
	drivers = append([]Driver{appDriver{}}, drivers...)
}

var chromeVersion = regexp.MustCompile(`(\d+)\.\d+\.\d+\.\d+`)

// findChrome returns the Chrome executable and its major version.
func findChrome() (path, major string) {
	if !execSupported {
		return "", ""
	}
	var candidates []string
	switch runtime.GOOS {
	case "darwin":
		candidates = []string{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}
		if h, err := os.UserHomeDir(); err == nil {
			candidates = append(candidates, filepath.Join(h, candidates[0]))
		}
	case "windows":
		for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
			if d := os.Getenv(env); d != "" {
				candidates = append(candidates, filepath.Join(d, `Google\Chrome\Application\chrome.exe`))
			}
		}
	default:
		for _, n := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
			if p, err := exec.LookPath(n); err == nil {
				candidates = append(candidates, p)
			}
		}
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err != nil {
			continue
		}
		if runtime.GOOS == "windows" {
			// chrome.exe --version prints nothing on Windows; the version is
			// the name of a directory next to it.
			entries, _ := os.ReadDir(filepath.Dir(c))
			for _, e := range entries {
				if m := chromeVersion.FindStringSubmatch(e.Name()); e.IsDir() && m != nil {
					return c, m[1]
				}
			}
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		out, err := exec.CommandContext(ctx, c, "--version").Output()
		cancel()
		if m := chromeVersion.FindStringSubmatch(string(out)); err == nil && m != nil {
			return c, m[1]
		}
	}
	return "", ""
}

type appDriver struct{}

func (appDriver) Name() string                  { return "app" }
func (appDriver) Capabilities(*Agent) []string  { return androidChromeCapabilities() } // desktop apps come via SysInfo.Apps
func (appDriver) Accepts(spec api.RunSpec) bool { return spec.App != nil }
func (appDriver) Start(ctx context.Context, s *supervisor, spec api.RunSpec, restore []byte) (process, error) {
	if spec.App.Name != "google-chrome" {
		return nil, fmt.Errorf("no driver for app %q", spec.App.Name)
	}
	if runtime.GOOS == "android" {
		return startAndroidChrome(s, spec, restore)
	}
	bin, _ := findChrome()
	if bin == "" {
		return nil, errors.New("google-chrome is not installed")
	}
	profile := filepath.Join(s.a.o.StateDir, "apps", SanitizeName(spec.Program), "chrome")
	if err := os.MkdirAll(profile, 0o700); err != nil {
		return nil, err
	}
	_ = os.Remove(filepath.Join(profile, "DevToolsActivePort"))
	var tabs chromeState
	if len(restore) > 0 {
		_ = json.Unmarshal(restore, &tabs)
	}
	args := []string{
		"--user-data-dir=" + profile,
		"--remote-debugging-port=0",
		"--remote-allow-origins=http://127.0.0.1",
		"--no-first-run", "--no-default-browser-check", "--disable-session-crashed-bubble",
	}
	// Flags go on the command line; pages are opened over the DevTools
	// protocol, which also works for headless Chrome.
	var pages []string
	for _, a := range spec.App.Args {
		if strings.HasPrefix(a, "-") {
			args = append(args, a)
		} else {
			pages = append(pages, a)
		}
	}
	if len(tabs.Tabs) > 0 {
		pages = pages[:0]
		for _, t := range tabs.Tabs {
			pages = append(pages, t.URL)
		}
		fmt.Fprintf(s.out, "restoring %d tabs saved on %s (%s)\n", len(tabs.Tabs), tabs.Machine, tabs.OS)
	}
	cmd := exec.Command(bin, args...)
	cmd.Stdout, cmd.Stderr = s.out, s.out
	setProcAttr(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &chromeProcess{execProcess: execProcess{cmd: cmd}, profile: profile, machine: s.a.o.Name, os: s.a.info.OS}
	go p.open(pages, s.out)
	return p, nil
}

// open waits for the DevTools port and opens the pages in new tabs.
func (p *chromeProcess) open(pages []string, out io.Writer) {
	var port string
	for i := 0; i < 60 && port == ""; i++ {
		if raw, err := os.ReadFile(filepath.Join(p.profile, "DevToolsActivePort")); err == nil {
			port = strings.TrimSpace(strings.SplitN(string(raw), "\n", 2)[0])
		} else {
			time.Sleep(500 * time.Millisecond)
		}
	}
	if port == "" {
		fmt.Fprintln(out, "chrome: DevTools port did not appear")
		return
	}
	c := http.Client{Timeout: 10 * time.Second}
	for _, pg := range pages {
		u, err := url.Parse(pg)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			continue
		}
		req, _ := http.NewRequest(http.MethodPut, "http://127.0.0.1:"+port+"/json/new?"+pg, nil)
		resp, err := c.Do(req)
		if err != nil {
			fmt.Fprintf(out, "chrome: open %s: %v\n", pg, err)
			continue
		}
		resp.Body.Close()
		fmt.Fprintf(out, "opened %s\n", pg)
	}
}

type chromeTab struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

type chromeState struct {
	Tabs    []chromeTab `json:"tabs"`
	Machine string      `json:"machine,omitempty"`
	OS      string      `json:"os,omitempty"`
}

type chromeProcess struct {
	execProcess
	profile, machine, os string

	mu   sync.Mutex
	last []byte
}

// Checkpoint lists the open pages over the DevTools protocol. Once Chrome
// is gone it returns the last list it got.
func (p *chromeProcess) Checkpoint() ([]byte, error) {
	b, err := p.snapshot()
	p.mu.Lock()
	defer p.mu.Unlock()
	if err == nil {
		p.last = b
	}
	return p.last, nil
}

func (p *chromeProcess) snapshot() ([]byte, error) {
	raw, err := os.ReadFile(filepath.Join(p.profile, "DevToolsActivePort"))
	if err != nil {
		return nil, err
	}
	port := strings.TrimSpace(strings.SplitN(string(raw), "\n", 2)[0])
	return cdpTabs(&http.Client{Timeout: 3 * time.Second}, "http://127.0.0.1:"+port, p.machine, p.os)
}

// cdpTabs lists the open http(s) pages of the Chrome whose DevTools HTTP
// endpoint is at base, as a chrome-cdp checkpoint.
func cdpTabs(c *http.Client, base, machine, os string) ([]byte, error) {
	resp, err := c.Get(base + "/json/list")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("devtools: %s", resp.Status)
	}
	var targets []struct {
		Type, Title, URL string
	}
	if err := json.NewDecoder(resp.Body).Decode(&targets); err != nil {
		return nil, err
	}
	st := chromeState{Machine: machine, OS: os, Tabs: []chromeTab{}}
	for _, t := range targets {
		if t.Type == "page" && (strings.HasPrefix(t.URL, "http://") || strings.HasPrefix(t.URL, "https://")) {
			st.Tabs = append(st.Tabs, chromeTab{Title: t.Title, URL: t.URL})
		}
	}
	return json.Marshal(st)
}

// Stop saves the tabs before Chrome goes away.
func (p *chromeProcess) Stop() {
	_, _ = p.Checkpoint()
	p.execProcess.Stop()
}
